//go:build tools

// Package web names the modules make page reads the page's scripts from beside
// those vif links, so go.mod pins each one's version and go mod tidy keeps it:
// tidy reads this file, which no build compiles.
package web

import _ "github.com/lixenwraith/qr" // web/qr.js, the share button's QR code
