module github.com/lixenwraith/vif/android

go 1.27.5

require (
	github.com/lixenwraith/terminal v0.39.1
	github.com/lixenwraith/vif v0.0.0
	github.com/lixenwraith/vmath v0.7.0
)

require (
	github.com/lixenwraith/ascimage v0.1.9 // indirect
	github.com/lixenwraith/audio v0.71.0 // indirect
	github.com/lixenwraith/auth v0.10.0 // indirect
	github.com/lixenwraith/color v0.3.0 // indirect
	github.com/lixenwraith/config v0.8.1 // indirect
	github.com/lixenwraith/genetic v0.4.1 // indirect
	github.com/lixenwraith/log v0.6.0 // indirect
	github.com/lixenwraith/toml v0.13.0 // indirect
	golang.org/x/crypto v0.62.0 // indirect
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
