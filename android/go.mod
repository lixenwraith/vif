module github.com/lixenwraith/vif/android

go 1.27.4

require (
	github.com/lixenwraith/terminal v0.12.2
	github.com/lixenwraith/vif v0.0.0
	github.com/lixenwraith/vmath v0.2.0
)

require (
	github.com/lixenwraith/ascimage v0.1.5 // indirect
	github.com/lixenwraith/audio v0.63.1 // indirect
	github.com/lixenwraith/auth v0.8.0 // indirect
	github.com/lixenwraith/color v0.1.9 // indirect
	github.com/lixenwraith/config v0.5.0 // indirect
	github.com/lixenwraith/genetic v0.4.1 // indirect
	github.com/lixenwraith/log v0.5.1 // indirect
	github.com/lixenwraith/toml v0.10.1 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/mobile v0.0.0-20261210021432-8278c22f72ca // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/term v0.49.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
)

replace github.com/lixenwraith/vif => ../

tool (
	golang.org/x/mobile/cmd/gobind
	golang.org/x/mobile/cmd/gomobile
)
