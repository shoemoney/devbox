# Round2 response

Fresh Codex review9.71/10 (eyeballed):10,10,10,10,9,9,10. One minor enrollment transition finding accepted. On state/step changes the wizard resets its scroll body immediately and on the next frame, while preserving input focus without scrolling the new heading away. Same-step live updates do not reset user scroll.

The production temporal test found a capture-timing defect: reduced-motion screencast emits only changed frames. Encoding those at an assumed8fps compressed long pauses and made ordinary scroll changes look like brief flashes. collect_hardware.py now preserves original compositor timestamps through a concat timeline resampled to12fps. Original failing metrics are retained for inspection; the detector thresholds and injected-flash requirements are unchanged. Header crop inspection also identified native Mac elastic overscroll displacement. The dashboard suppresses vertical root overscroll to keep its header steady while normal scrolling and ambient parallax remain.

The corrected production build must be recaptured and gated before release. Second jury-seat choice remains pending.
