module github.com/lixenwraith/vif/android

go 1.27.4

require (
	github.com/lixenwraith/terminal v0.8.2
	github.com/lixenwraith/vif v0.0.0
)

require (
	github.com/lixenwraith/ascimage v0.1.4 // indirect
	github.com/lixenwraith/audio v0.61.0 // indirect
	github.com/lixenwraith/auth v0.7.0 // indirect
	github.com/lixenwraith/color v0.1.8 // indirect
	github.com/lixenwraith/genetic v0.4.0 // indirect
	github.com/lixenwraith/log v0.2.2 // indirect
	github.com/lixenwraith/toml v0.10.0 // indirect
	golang.org/x/crypto v0.60.0 // indirect
	golang.org/x/mobile v0.0.0-20261202152028-1141fba19917 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/term v0.48.0 // indirect
	golang.org/x/tools v0.53.0 // indirect
)

replace github.com/lixenwraith/vif => ../

tool (
	golang.org/x/mobile/cmd/gobind
	golang.org/x/mobile/cmd/gomobile
)
