// Package deploy embeds the systemd units so the binary can install them.
package deploy

import "embed"

//go:embed systemd/*.service systemd/*.timer
var Units embed.FS
