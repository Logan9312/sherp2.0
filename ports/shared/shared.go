package shared

import "embed"

//go:embed *.sql commands.json photos.json
var Files embed.FS
