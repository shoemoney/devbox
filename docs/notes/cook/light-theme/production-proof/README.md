# Superseded capture pass

These pre-final candidate captures used an assumed8fps for event-driven screencast frames. The reduced-motion case failed the detector. The retained rejected-reduced metrics/contact sheet show ordinary scrolling compressed into a brief transition, plus native elastic overscroll moving the header. They are not an accepted release gate.

The final gate in ../production-proof-final/ preserves actual compositor timestamps and checks the candidate with root overscroll suppressed. Detector thresholds and injected-flash requirements remain unchanged. All four final cases passed.
