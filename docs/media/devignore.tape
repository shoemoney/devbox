# Nested .devignore, recorded with the real devbox binary against a real hub.
# Re-record: VHS=1 A_HOME=<laptop home> A_CFG=<laptop config dir> B_HOME=<desktop home> B_CFG=<desktop config dir> \
#   PATH=<dir with devbox>:$PATH vhs docs/media/devignore.tape
Output docs/media/devignore.gif
Set Shell bash
Set FontSize 17
Set Width 980
Set Height 400
Set Padding 18
Set TypingSpeed 30ms
Set Theme "Catppuccin Mocha"
Hide
Type "export HOME=$A_HOME XDG_CONFIG_HOME=$A_CFG PS1='laptop$ '; rm -rf ~/projects/ignore-demo; mkdir -p ~/projects/ignore-demo/src ~/projects/ignore-demo/cache; cd ~/projects/ignore-demo; echo hi > a.log; echo x > cache/blob; echo keep > src/keep.log; echo drop > src/other.log; echo 'print(1)' > src/app.py; printf '*.log\ncache/\n' > .devignore; printf '!keep.log\n' > src/.devignore; clear" Enter
Sleep 500ms
Show
Type "cat .devignore src/.devignore" Enter
Sleep 2s
Type "find . -type f | sort" Enter
Sleep 2.5s
Type "devbox publish . ignore-demo" Enter
Sleep 4s
Hide
Type "export HOME=$B_HOME XDG_CONFIG_HOME=$B_CFG PS1='desktop$ '; clear; cd ~" Enter
Sleep 500ms
Show
Type "devbox mount ignore-demo ~/devbox/ignore-demo" Enter
Sleep 4s
Type "cd ~/devbox/ignore-demo && find . -type f -not -path './.devbox/*' | sort" Enter
Sleep 5s
