# Generated from cmd/vif/usage.go by TestGeneratedFilesAreTheHelpTable; do not edit.
_vif() {
	local cur=${COMP_WORDS[COMP_CWORD]} prev=${COMP_WORDS[COMP_CWORD-1]}
	COMPREPLY=()
	if [[ $cur == = ]]; then prev+==; cur=; elif [[ $prev == = ]]; then prev=${COMP_WORDS[COMP_CWORD-2]}=; fi
	case $prev in
	-host|-host=) ;;
	-listing|-listing=) mapfile -t COMPREPLY < <(compgen -W 'public private' -- "$cur") ;;
	-serve|-serve=) ;;
	-cert|-cert=) compopt -o default ;;
	-key|-key=) compopt -o default ;;
	-passphrase|-passphrase=) ;;
	-passphrase-file|-passphrase-file=) compopt -o default ;;
	-admit|-admit=) ;;
	-ca|-ca=) compopt -o default ;;
	-join|-join=) ;;
	-place|-place=) ;;
	-spectate|-spectate=) ;;
	-spectators|-spectators=) ;;
	-spectate-domain|-spectate-domain=) mapfile -t COMPREPLY < <(compgen -W 'shared player' -- "$cur") ;;
	-name|-name=) ;;
	-players|-players=) ;;
	-authority|-authority=) mapfile -t COMPREPLY < <(compgen -W 'host migrate' -- "$cur") ;;
	-slow-window|-slow-window=) ;;
	-slow-late|-slow-late=) ;;
	-slow-bytes|-slow-bytes=) ;;
	-shed-window|-shed-window=) ;;
	-listen|-listen=) ;;
	-relay|-relay=) ;;
	-size|-size=) ;;
	-probe|-probe=) ;;
	-first-join|-first-join=) ;;
	-empty|-empty=) ;;
	-drain|-drain=) ;;
	-config-dir|-config-dir=) compopt -o dirnames ;;
	-s|-s=|-config-scenario|-config-scenario=) compopt -o default ;;
	-f|-f=|-config-content|-config-content=) compopt -o default ;;
	-k|-k=|-config-keymap|-config-keymap=) compopt -o default ;;
	-config-music|-config-music=) compopt -o default ;;
	-config-sounds|-config-sounds=) compopt -o default ;;
	-color|-color=) mapfile -t COMPREPLY < <(compgen -W 'auto 256 true' -- "$cur") ;;
	-g=|-gui=) mapfile -t COMPREPLY < <(compgen -W 'false' -- "$cur") ;;
	-maximized=) mapfile -t COMPREPLY < <(compgen -W 'false' -- "$cur") ;;
	-fullscreen=) mapfile -t COMPREPLY < <(compgen -W 'false' -- "$cur") ;;
	-scale|-scale=) ;;
	-mute=) mapfile -t COMPREPLY < <(compgen -W 'false' -- "$cur") ;;
	-ab|-ab=|-audio-backend|-audio-backend=) ;;
	-nw=|-no-wait=) mapfile -t COMPREPLY < <(compgen -W 'false' -- "$cur") ;;
	-seed|-seed=) ;;
	-speed|-speed=) ;;
	-tick|-tick=) ;;
	-script|-script=) compopt -o default ;;
	-games|-games=) ;;
	-r|-r=|-replay|-replay=) compopt -o default ;;
	-l=|-log=) compopt -o dirnames ;;
	-lv|-lv=|-log-level|-log-level=) ;;
	-ls|-ls=|-log-scope|-log-scope=) ;;
	-lt|-lt=|-log-stat|-log-stat=) ;;
	-lr|-lr=|-log-recorder|-log-recorder=) ;;
	-log-session-id|-log-session-id=) ;;
	-j=|-journal=) compopt -o dirnames ;;
	-mw=|-music-wav=) compopt -o dirnames ;;
	-dev=) mapfile -t COMPREPLY < <(compgen -W 'false' -- "$cur") ;;
	*) mapfile -t COMPREPLY < <(compgen -W '-host -listing -serve -cert -key -selfsign -passphrase -passphrase-file -admit -ca -join -place -spectate -spectators -spectate-domain -name -players -bot -authority -no-cheats -slow-window -slow-late -slow-bytes -shed-window -listen -relay -size -probe -first-join -empty -drain -d -config-embedded -no-config -config-dir -s -config-scenario -f -config-content -k -config-keymap -config-music -config-sounds -color -g -gui -cli -maximized -fullscreen -scale -mute -ab -audio-backend -nw -no-wait -seed -speed -tick -script -headless -games -field -watch -r -replay -check -schema -l -log -lv -log-level -ls -log-scope -lt -log-stat -lr -log-recorder -log-session-id -log-stdout -j -journal -mw -music-wav -dev -h -help -version' -- "$cur") ;;
	esac
}
complete -F _vif vif
