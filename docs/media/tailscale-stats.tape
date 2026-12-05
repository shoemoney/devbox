# How little devbox uses. Recorded on dev3 (a box on the tailnet) while 6 boxes synced real files.
# `measured` prints the samples saved in tailscale-resource-samples.json (hub sampled over AWS SSM
# every 2 s for 120 s; see that file's "method"). healthz and the ps snapshot are live.
Output tailscale-stats.gif
Output tailscale-stats.mp4
Set Shell bash
Set FontFamily "DejaVu Sans Mono"
Set FontSize 27
Set Width 1200
Set Height 600
Set Padding 28
Set TypingSpeed 22ms
Set Theme { "name": "devbox", "black": "#0b1a12", "red": "#ff3d86", "green": "#39ff14", "yellow": "#ffd166", "blue": "#2ee6ff", "magenta": "#ff5cc0", "cyan": "#00ff9c", "white": "#b0e6c9", "brightBlack": "#4d6b5a", "brightRed": "#ff6fa3", "brightGreen": "#7dffb0", "brightYellow": "#ffe08a", "brightBlue": "#7af0ff", "brightMagenta": "#ff8fd6", "brightCyan": "#5cffb8", "brightWhite": "#e8fff3", "background": "#010a06", "foreground": "#c8ffe0", "selection": "#08281a", "cursor": "#00ff9c" }
Hide
Type "cd /var/tmp/devbox-tsmedia-run/dist; source tailscale-stats-measured.sh; export BOX=$(cat ../dev3/daemon.pidnum) PS1='\[\e[1;32m\]dev3\[\e[0m\]$ '; clear" Enter
Sleep 400ms
Show
Type "measured | head -5" Enter
Sleep 3.5s
Type "curl -s http://devbox-demo:8080/healthz" Enter
Sleep 1.5s
Type "ps -o rss,pcpu,comm -p $BOX  # snapshot, this instant" Enter
Sleep 2.5s
Type "du -b devbox*" Enter
Sleep 2.5s
Type "clear; measured" Enter
Sleep 14s
