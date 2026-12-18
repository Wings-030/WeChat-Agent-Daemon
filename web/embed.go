package web

import "embed"

// Assets contains the embedded P0 Chinese WebUI static files.
//
//go:embed index.html style.css app.js
var Assets embed.FS
