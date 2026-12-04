#!/usr/bin/env python3
"""Temporal pixel regression gate. Requires ffmpeg, ffprobe, Pillow and numpy."""
import argparse
from collections import deque
import hashlib
import json
from pathlib import Path
import subprocess
import sys

import numpy as np
from PIL import Image, ImageDraw


def rect(value):
    try:
        values = tuple(int(v) for v in value.split(','))
        assert len(values) == 4 and min(values[:2]) >= 0 and min(values[2:]) > 0
        return values
    except (ValueError, AssertionError):
        raise argparse.ArgumentTypeError('Use x,y,width,height in recording pixels')


def interval(value):
    try:
        start, end = map(float, value.split(':'))
        assert 0 <= start < end
        return start, end
    except (ValueError, AssertionError):
        raise argparse.ArgumentTypeError('Use start:end seconds, with end > start >= 0')


def difference(a, b):
    d = np.abs(np.subtract(a, b, dtype=np.int16))
    return float(d.mean()), float((d.max(axis=2) > 20).mean())


def thumbnail(frame, caption):
    im = Image.fromarray(frame)
    im.thumbnail((300, 180))
    tile = Image.new('RGB', (300, 207), '#dddddd')
    tile.paste(im, (0, 0))
    ImageDraw.Draw(tile).text((5, 185), caption[:48], fill='black')
    return tile


def analyze(frames, fps, stable, animated, windows, static=False):
    """Bounded frame storage; retain scalar metrics and contact-sheet thumbnails."""
    history = deque(maxlen=5)
    events, transitions, stable_transitions, motion, samples = [], [], [], [], []
    count = 0
    prev = None
    for i, frame in enumerate(frames):
        count += 1
        t = i / fps
        if i % max(1, round(fps * 2)) == 0 and len(samples) < 24:
            samples.append(thumbnail(frame, f'{t:.3f}s sample'))
        if prev is not None:
            mad, changed = difference(prev, frame)
            transitions.append({'frame': i, 'seconds': round(t, 4),
                                'mean_abs_delta': round(mad, 4), 'changed_fraction': round(changed, 5)})
            for j, r in enumerate(stable):
                sm, sc = difference(prev[r], frame[r])
                stable_transitions.append({'frame': i, 'region': f'stable_{j}',
                                           'mean_abs_delta': round(sm, 4), 'changed_fraction': round(sc, 5)})
            if animated is not None:
                am, ac = difference(prev[animated], frame[animated])
                motion.append((t, am, ac))
        history.append((i, frame))
        # A sustained modal/route change does not return to its original image
        # in 1–3 frames, so does not meet this transient-discontinuity rule.
        for length in range(1, min(3, len(history) - 2) + 1):
            seq = list(history)[-(length + 2):]
            before, after = seq[0][1], seq[-1][1]
            for name, roi in [('viewport', np.s_[:, :, :])] + [
                    (f'stable_{j}', r) for j, r in enumerate(stable)]:
                a, z = before[roi], after[roi]
                back, _ = difference(a, z)
                mids = [difference(a, f[roi]) for _, f in seq[1:-1]]
                exits = [difference(z, f[roi]) for _, f in seq[1:-1]]
                threshold, coverage = (18, .18) if name == 'viewport' else (12, .12)
                jump = min(m for m, _ in mids + exits)
                changed = min(c for _, c in mids + exits)
                # A near-white theme still loses text/logo structure in a white
                # blank. Do not exempt white pixels: detect collapse to a flat
                # extreme even when the average luminance jump is modest.
                blank = all((int(f[roi].min()) >= 250 or int(f[roi].max()) <= 5)
                            for _, f in seq[1:-1])
                structural_blank = blank and float(a.std()) > 4 and jump > 1.5
                if ((jump > threshold and changed > coverage) or structural_blank) and back < max(1 if structural_blank else 5, jump * .4):
                    event = {'first_frame': seq[1][0], 'last_frame': seq[-2][0],
                             'seconds': round(seq[1][0] / fps, 4), 'region': name,
                             'jump_mean_abs_delta': round(jump, 3), 'changed_fraction': round(changed, 4),
                             'return_mean_abs_delta': round(back, 3),
                             'reason': 'blank structure loss then return' if structural_blank else 'brief discontinuity then return'}
                    events.append(event)
                    if len(events) <= 12:
                        for fi, f in seq:
                            samples.append(thumbnail(f, f'{fi / fps:.3f}s {name} suspect'))
        prev = frame
    failures = []
    if count < 5:
        failures.append('insufficient decoded frames (need at least five)')
    if events:
        failures.append(f'{len(events)} transient region detections; inspect contact sheet')
    animation = []
    if not static:
        if animated is None or not windows:
            failures.append('active mode requires --animated-roi and --animation-window')
        for start, end in windows:
            # Exclude interval boundary, where a preceding scroll could fake activity.
            selected = [(t, m, c) for t, m, c in motion if start + 1 / fps <= t <= end]
            active = [(t, m, c) for t, m, c in selected if m >= .12 and c >= .002]
            enough = (len(selected) >= max(4, int(fps * .5)) and len(active) >= 3
                      and len(active) / max(1, len(selected)) >= .05
                      and end <= count / fps + 1 / fps)
            animation.append({'window_seconds': [start, end], 'compared_frames': len(selected),
                              'active_frame_pairs': len(active), 'passed': enough,
                              'max_mean_abs_delta': round(max((m for _, m, _ in selected), default=0), 4),
                              'mean_abs_delta': round(float(np.mean([m for _, m, _ in selected])) if selected else 0, 4)})
            if not enough:
                failures.append(f'animation frozen or insufficient visible activity in {start}:{end}s')
    return {'passed': not failures, 'failures': failures, 'frames': count, 'fps': fps,
            'duration_seconds': count / fps, 'transient_events': events,
            'frame_differences': transitions, 'animation': animation,
            'stable_frame_differences': stable_transitions,
            'motion_policy': 'explicit reduced-motion static' if static else 'active ROI required'}, samples


def probe(path):
    data = subprocess.check_output(['ffprobe', '-v', 'error', '-select_streams', 'v:0',
                                    '-show_entries', 'stream=width,height,avg_frame_rate', '-of', 'json', str(path)])
    stream = json.loads(data)['streams'][0]
    num, den = map(int, stream['avg_frame_rate'].split('/'))
    if den == 0 or num == 0:
        raise ValueError('recording has no usable frame rate')
    return stream['width'], stream['height'], num / den


def decode(path, viewport, width):
    x, y, w, h = viewport
    outw = min(w, width)
    outh = max(1, round(h * outw / w))
    command = ['ffmpeg', '-v', 'error', '-threads', '1', '-i', str(path), '-an',
               '-vf', f'crop={w}:{h}:{x}:{y},scale={outw}:{outh}', '-vsync', '0',
               '-f', 'rawvideo', '-pix_fmt', 'rgb24', '-']
    def iterator():
        proc = subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        try:
            while True:
                size = outw * outh * 3
                chunks = bytearray()
                while len(chunks) < size:
                    chunk = proc.stdout.read(size - len(chunks))
                    if not chunk:
                        break
                    chunks.extend(chunk)
                if not chunks:
                    break
                if len(chunks) != size:
                    raise ValueError('truncated decoded frame')
                yield np.frombuffer(chunks, dtype=np.uint8).reshape(outh, outw, 3)
            if proc.wait() != 0:
                raise ValueError('ffmpeg decoding failed; verify recording with ffprobe')
        finally:
            proc.stdout.close()
            if proc.poll() is None:
                proc.terminate()
            try:
                proc.wait(timeout=3)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
    return iterator(), outw, outh


def self_test(real_frame, fps):
    """Mutate an actual decoded frame, removing scrolling as a confounder."""
    base = np.array(real_frame, copy=True)
    image = Image.fromarray(base)
    image.thumbnail((256, 256))
    base = np.array(image)
    stable = [np.s_[:, :, :]]
    results = {}
    for color, value in [('white', 255), ('black', 0)]:
        # Very near blank source cannot prove a visible same-color mutation.
        if difference(base, np.full_like(base, value))[0] <= 1.5 or float(base.std()) <= 4:
            raise ValueError(f'self-test needs a nonblank real frame distinguishable from {color}')
        for duration in (1, 2, 3):
            frames = [base.copy() for _ in range(12)]
            for i in range(4, 4 + duration):
                frames[i][:] = value
            result, _ = analyze(frames, fps, stable, None, [], static=True)
            detected = any(e['first_frame'] <= 4 <= e['last_frame'] for e in result['transient_events'])
            if result['passed'] or not detected:
                raise AssertionError(f'{color} flash {duration} frames escaped detection')
            results[f'{color}_{duration}_frames_rejected'] = True
    count = max(30, round(fps * 2))
    frozen, _ = analyze((base for _ in range(count)), fps, stable, np.s_[:, :, :], [(0, 1)])
    if frozen['passed'] or not any('frozen' in f for f in frozen['failures']):
        raise AssertionError('frozen animation escaped detection')
    results['frozen_animation_rejected'] = True
    clean, _ = analyze((base for _ in range(12)), fps, stable, None, [], static=True)
    if not clean['passed']:
        raise AssertionError('legitimate static reduced-motion image rejected')
    results['reduced_motion_static_passes'] = True
    # A sparse text-like structure derived from the actual source, on white,
    # exercises blank detection below the generic 18-level jump threshold.
    highkey = np.full_like(base, 252)
    darkest = np.argsort(base.mean(axis=2), axis=None)[:max(1, base.shape[0] * base.shape[1] // 20)]
    highkey.reshape(-1, 3)[darkest] = 64
    light_flash = [highkey] * 4 + [np.full_like(base, 255)] + [highkey] * 4
    result, _ = analyze(light_flash, fps, stable, None, [], static=True)
    if result['passed']:
        raise AssertionError('white flash on sparse light theme escaped detection')
    results['white_flash_on_light_structure_rejected'] = True
    moving = []
    for i in range(count):
        frame = base.copy()
        # Deliberately visible moving stripe over decoded real imagery.
        left = (i * 7) % max(1, frame.shape[1] - 16)
        frame[:, left:left + 16] = 0 if i % 2 else 255
        moving.append(frame)
    active, _ = analyze(moving, fps, [], np.s_[:, :, :], [(0, 1)])
    # Only assert the animation sub-gate: test stripes can themselves flicker.
    if not active['animation'][0]['passed']:
        raise AssertionError('visible animation never passes activity sub-gate')
    results['visible_animation_activity_passes'] = True
    # A persistent white dialog/page transition is intentionally not a flash.
    sustained = [base] * 6 + [np.full_like(base, 255)] * 8
    result, _ = analyze(sustained, fps, stable, None, [], static=True)
    if not result['passed']:
        raise AssertionError('sustained transition misclassified as flash')
    results['sustained_transition_passes'] = True
    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__, epilog='Next: inspect metrics.json and contact-sheet.jpg; fix flagged events and recapture, or exit without accepting this gate.')
    parser.add_argument('clip', type=Path)
    parser.add_argument('--output', type=Path, default=Path('motion-check'))
    parser.add_argument('--viewport', type=rect, help='crop x,y,w,h in original recording pixels')
    parser.add_argument('--stable-roi', type=rect, action='append', default=[], help='repeat for header/logo; coordinates relative to cropped viewport')
    parser.add_argument('--animated-roi', type=rect, help='visible renderer-only patch, relative to cropped viewport')
    parser.add_argument('--animation-window', type=interval, action='append', default=[], help='repeat stationary intervals with no scrolling, pointer, menus, or text updates')
    parser.add_argument('--reduced-motion-static', action='store_true', help='explicitly permit static reduced-motion/fallback capture; no active-animation claim')
    parser.add_argument('--max-width', type=int, default=960, help='analysis width; use full recording width for subtle motion')
    parser.add_argument('--self-test', action='store_true', help='inject white/black flashes into a decoded real frame and assert frozen rejection')
    parser.add_argument('--backend-note', default='unverified; pixels cannot identify rendering backend', help='external harness backend evidence/provenance, recorded verbatim')
    args = parser.parse_args()
    if args.max_width < 32:
        parser.error('--max-width must be at least 32')
    try:
        width, height, fps = probe(args.clip)
        viewport = args.viewport or (0, 0, width, height)
        x, y, w, h = viewport
        if x + w > width or y + h > height:
            raise ValueError('viewport exceeds recording dimensions')
        frames, outw, outh = decode(args.clip, viewport, args.max_width)
        def roi(r):
            rx, ry, rw, rh = r
            if rx + rw > w or ry + rh > h:
                raise ValueError(f'ROI {r} exceeds cropped viewport')
            left, top = int(rx * outw / w), int(ry * outh / h)
            right, bottom = int((rx + rw) * outw / w), int((ry + rh) * outh / h)
            if right <= left or bottom <= top:
                raise ValueError('ROI disappears at analysis resolution; increase --max-width')
            return np.s_[top:bottom, left:right, :]
        stable = [roi(r) for r in args.stable_roi] or [np.s_[:max(1, round(outh * .09)), :, :]]
        animated = roi(args.animated_roi) if args.animated_roi else None
        first = next(frames)
        tests = self_test(first, fps) if args.self_test else None
        def all_frames():
            yield first
            yield from frames
        result, samples = analyze(all_frames(), fps, stable, animated, args.animation_window, args.reduced_motion_static)
        with args.clip.open('rb') as source:
            digest = hashlib.file_digest(source, 'sha256').hexdigest()
        result.update({'clip': str(args.clip.resolve()), 'clip_sha256': digest,
                       'source_dimensions': [width, height], 'viewport': viewport,
                       'analysis_dimensions': [outw, outh], 'stable_rois': args.stable_roi or ['default top 9%'],
                       'animated_roi': args.animated_roi, 'backend_note': args.backend_note,
                       'self_test': tests,
                       'limitations': ['Pixel activity cannot prove WebGPU or hardware acceleration.',
                                       'Stationary windows and renderer-only ROI must be established by capture harness.',
                                       'Detects 1–3 frame returns; longer blanks, slow fades, persistent corruption need visual review.',
                                       'Small flashes below spatial/change thresholds or subframe flashes can escape.',
                                       'Frame times use average FPS; variable-frame-rate timestamp gaps are not measured.',
                                       'Capture compression/downscaling can conceal subtle animation or introduce pixel noise.']})
        args.output.mkdir(parents=True, exist_ok=True)
        (args.output / 'metrics.json').write_text(json.dumps(result, indent=2) + '\n')
        sheet = Image.new('RGB', (900, 207 * max(1, (len(samples) + 2) // 3)), 'white')
        for i, sample in enumerate(samples):
            sheet.paste(sample, (i % 3 * 300, i // 3 * 207))
        sheet.save(args.output / 'contact-sheet.jpg', quality=90)
        print(json.dumps({'passed': result['passed'], 'failures': result['failures'], 'output': str(args.output), 'self_test': tests}))
        print('Next: [1 recommended] Inspect metrics/contact sheet; [2] Fix and recapture flagged motion; [3] Exit without accepting gate.')
        return 0 if result['passed'] else 1
    except (OSError, ValueError, KeyError, IndexError, StopIteration, subprocess.SubprocessError, AssertionError) as exc:
        print(f'motion-check error: {exc}', file=sys.stderr)
        print('Next: [1 recommended] Correct clip/ROI arguments and rerun; [2] Run --help; [3] Exit without accepting gate.', file=sys.stderr)
        return 2


if __name__ == '__main__':
    sys.exit(main())
