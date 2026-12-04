#!/usr/bin/env python3
"""Encode saved hueb compositor frames, run the temporal gate, retain compact evidence."""
import argparse
import json
from pathlib import Path
import shutil
import subprocess
import numpy as np
from PIL import Image

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('source', type=Path, help='directory containing desktop/phone/reduced/canvas capture folders')
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--cases', nargs='+', default=['desktop', 'phone', 'reduced', 'canvas'], help='capture folders to check (default: all four production cases)')
    args = parser.parse_args()
    script = Path(__file__).with_name('motion_check.py')
    summary = {}
    for name in args.cases:
        source = args.source / name
        manifest = json.loads((source / 'manifest.json').read_text())
        if name == 'canvas' and (manifest['provenance']['backend'] != 'canvas' or manifest['provenance']['ambient'] != 'canvas'):
            raise RuntimeError('Canvas case did not use Canvas for both rendering layers')
        clip = source / 'interaction.mp4'
        timeline = []
        frames = manifest['frames']
        for i, frame in enumerate(frames):
            png = (source / 'frames' / f'frame-{i:04d}.png').resolve()
            timeline.append("file '"+str(png).replace("'", "'\\''")+"'")
            duration = max(.001, frames[i+1]['seconds']-frame['seconds']) if i+1<len(frames) else .125
            timeline.append(f'duration {duration:.6f}')
        timeline.append(timeline[-2])
        concat = source / 'timeline.ffconcat'
        concat.write_text('ffconcat version 1.0\n'+'\n'.join(timeline)+'\n')
        subprocess.run(['ffmpeg', '-loglevel', 'error', '-y', '-f', 'concat', '-safe', '0', '-i', str(concat), '-vf', 'fps=12', '-c:v', 'libx264', '-crf', '23', '-pix_fmt', 'yuv420p', str(clip)], check=True)
        desktop = name == 'desktop'
        command = ['python3', str(script), str(clip), '--output', str(source / 'check'), '--stable-roi', '24,12,130,50' if desktop else '16,10,125,45', '--self-test', '--backend-note', 'hueb owned Chrome, Apple Metal where WebGPU; manifest has exact backend, preference transitions and frames. Clip preserves compositor capture timestamps, resampled to12fps; original timestamps retained in manifest.']
        if name == 'reduced':
            command.append('--reduced-motion-static')
        else:
            command += ['--animated-roi', '100,320,650,300' if desktop else '45,240,290,180', '--animation-window', '0:1.5']
        subprocess.run(command, check=True)
        metrics = json.loads((source / 'check/metrics.json').read_text())
        result = {'passed': metrics['passed'], 'backend': manifest['provenance']['backend'], 'atmosphere': manifest['provenance']['ambient'], 'adapter': manifest['provenance']['adapter'], 'page_errors': manifest['errors'], 'frames': len(manifest['frames']), 'self_test': metrics['self_test'], 'preference_transitions_checked': 'preferenceTransitions' in manifest}
        if (source / 'atmos-before.png').exists():
            a = np.asarray(Image.open(source / 'atmos-before.png').convert('RGB'), dtype=np.int16)
            b = np.asarray(Image.open(source / 'atmos-after.png').convert('RGB'), dtype=np.int16)
            delta = np.abs(a-b)
            result['ambient_mean_abs_delta'] = float(delta.mean())
            result['ambient_changed_fraction'] = float((delta.max(axis=2)>2).mean())
            if result['ambient_mean_abs_delta'] <= .1:
                raise RuntimeError(f'{name}: atmosphere-only imagery did not visibly advance')
        target = args.output / name
        target.mkdir(parents=True, exist_ok=True)
        for old, new in [('manifest.json','manifest.json'), ('interaction.mp4','interaction.mp4'), ('check/metrics.json','metrics.json'), ('check/contact-sheet.jpg','contact-sheet.jpg'), ('frames/frame-0008.png','sample.png'), ('atmos-before.png','atmos-before.png'), ('atmos-after.png','atmos-after.png')]:
            if (source / old).exists():
                shutil.copy2(source / old, target / new)
        summary[name] = result
    args.output.mkdir(parents=True, exist_ok=True)
    (args.output / 'summary.json').write_text(json.dumps(summary, indent=2)+'\n')
    print(json.dumps(summary, indent=2))


if __name__ == '__main__':
    try:
        main()
    except (OSError, ValueError, RuntimeError, KeyError, subprocess.SubprocessError) as error:
        print(f'Capture verification failed: {error}')
        print('Next: [1 recommended] Inspect the saved clip and metrics; [2] Correct capture/timing and rerun; [3] Exit without accepting this gate.')
        raise SystemExit(1)
    print('Next: [1 recommended] Inspect summary and contact sheets; [2] Retain verified evidence; [3] Exit.')
