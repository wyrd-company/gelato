# Records docs/user/assets/demo.gif: Gelato refuses a plain SSH key, OpenBao
# signs the key, and the certificate opens Gelato's terminal UI on a
# repository.
#
# Run it with `task demo`. docs/demo/run.sh plays it in the recorder container
# after seeding the demo stack, with GELATO_DEMO_HOME, BAO_ADDR and BAO_TOKEN
# set. GELATO_DEMO_HOME holds the user's throwaway key and an ssh_config that
# trusts only the demo server's host key.

Output docs/user/assets/demo.gif

Require bash
Require ssh
Require bao

Set Shell "bash"
Set FontFamily "DejaVu Sans Mono"
Set FontSize 20
Set Width 1280
Set Height 760
Set Theme "Catppuccin Mocha"
Set Padding 24
Set Margin 12
Set MarginFill "#11111b"
Set BorderRadius 8
Set WindowBar "Colorful"
Set TypingSpeed 30ms

# The ssh function keeps the session to the demo key, so the recording never
# reads the recorder's own SSH configuration, keys or agent.
Hide
Type 'cd "$GELATO_DEMO_HOME" && ssh() { command ssh -F ssh_config "$@"; } && PS2="  " && clear'
Enter
Show

Sleep 500ms
Type "ssh -p 23231 localhost"
Sleep 300ms
Enter
Wait+Screen /Permission denied/
Sleep 1.5s

Type "# Gelato only lets in SSH certificates that OpenBao signed."
Enter
Sleep 300ms
Type "bao write -field=signed_key ssh/sign/gelato \"
Enter
Type "public_key=@id_ed25519.pub \"
Enter
Type "valid_principals=user:ada,access-level:read > id_ed25519-cert.pub"
Sleep 300ms
Enter
Sleep 1s

Type "ssh -p 23231 localhost"
Sleep 300ms
Enter
Wait+Screen /Repositories/
Sleep 2.5s

# Open Platform API on its README.
Enter
Wait+Screen /Endpoints/
Sleep 3s

# Files: open main.go.
Tab
Sleep 1s
Down@400ms 2
Sleep 400ms
Enter
Wait+Screen /ListenAndServe/
Sleep 3s

# Commits: the history. The commit view's status bar uses a glyph that DejaVu
# Sans Mono lacks, which misaligns it, so the recording ends on the list.
Tab
Wait+Screen /Start the orders API/
Sleep 4s
