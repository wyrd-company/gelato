# Records docs/user/assets/tutorial.gif: the steps of the tutorial "Push your
# first repository with a certificate" (docs/user/push-your-first-repository.md),
# from making a key to the refused read-only push. Every command typed on
# screen is the tutorial's own, in its order.
#
# Run it with `task demo:tutorial`. docs/demo/run.sh plays it in the recorder
# container with BAO_ADDR and BAO_TOKEN set, after making ~/gelato-tutorial and
# writing the tutorial's ssh_config into it and setting Git's user name and
# email, which the tutorial sets in the clone.
#
# The recorder has no Docker. The hidden docker function below runs the bao
# part of the tutorial's `docker compose exec -T openbao bao ...` with the
# recorder's own OpenBao CLI, against the same OpenBao, so OpenBao signs the
# key as it does for a reader. The recording leaves out starting the stack,
# writing ssh_config and setting Git's user name and email, which run.sh does,
# and clears the screen out of sight between steps.

Output docs/user/assets/tutorial.gif

Require bash
Require ssh
Require git
Require bao

Set Shell "bash"
Set FontFamily "DejaVu Sans Mono"
Set FontSize 18
Set Width 1280
Set Height 760
Set Theme "Catppuccin Mocha"
Set Padding 24
Set Margin 12
Set MarginFill "#11111b"
Set BorderRadius 8
Set WindowBar "Colorful"
Set TypingSpeed 20ms

Hide
Type 'docker() { if [ "$1 $2 $3 $4 $5" = "compose exec -T openbao bao" ]; then shift 5; command bao "$@"; else echo "docker is not available in the recorder" >&2; return 1; fi; }'
Enter
Type 'cd ~/gelato-tutorial/gelato && PS2="  " && clear'
Enter
Show

# Make a key, and see Gelato refuse it.
Sleep 500ms
Type "ssh-keygen -t ed25519 -N '' -C ada -f ~/gelato-tutorial/ada"
Enter
Wait+Screen /randomart/
Sleep 1s
Hide
Type "clear"
Enter
Show
Type "ssh -F ~/gelato-tutorial/ssh_config gelato repo list"
Enter
Wait+Screen /Permission denied/
Sleep 2s

# Have OpenBao sign it, with write access.
Type "docker compose exec -T openbao bao write -field=signed_key ssh/sign/gelato \"
Enter
Type "public_key=- valid_principals=user:ada,access-level:write \"
Enter
Type "< ~/gelato-tutorial/ada.pub > ~/gelato-tutorial/ada-cert.pub"
Enter
Sleep 1s

# Create the repository, clone it and push a commit.
Type "ssh -F ~/gelato-tutorial/ssh_config gelato repo create hello"
Enter
Wait+Screen /Created repository hello/
Sleep 1.5s
Hide
Type "clear"
Enter
Show
Type 'export GIT_SSH_COMMAND="ssh -F $HOME/gelato-tutorial/ssh_config"'
Enter
Type "cd ~/gelato-tutorial"
Enter
Type "git clone gelato:hello"
Enter
Wait+Screen /empty repository/
Sleep 1s

Type "cd hello"
Enter

Type "printf '# Hello\n\nMy first repository on Gelato.\n' > README.md"
Enter
Type "git add README.md"
Enter
Type 'git commit -m "Say hello"'
Enter
Type "git branch -M main"
Enter
Type "git push -u origin main"
Enter
Wait+Screen /set up to track/
Sleep 2s
Hide
Type "clear"
Enter
Show
Type "ssh -F ~/gelato-tutorial/ssh_config gelato repo blob hello main README.md"
Enter
Wait+Screen /My first repository on Gelato/
Sleep 2s

# Sign the key again for reading only, and see the push refused.
Hide
Type "clear"
Enter
Show
Type "cd ~/gelato-tutorial/gelato"
Enter
Type "docker compose exec -T openbao bao write -field=signed_key ssh/sign/gelato \"
Enter
Type "public_key=- valid_principals=user:ada,access-level:read \"
Enter
Type "< ~/gelato-tutorial/ada.pub > ~/gelato-tutorial/ada-cert.pub"
Enter
Sleep 1s

Type "cd ~/gelato-tutorial/hello"
Enter
Type "printf 'Read-only now.\n' >> README.md"
Enter
Type 'git commit -am "Try to change it"'
Enter
Type "git push"
Enter
Wait+Screen /not authorized/
Sleep 4s
