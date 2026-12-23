package web

import "embed"

// Assets contains the embedded bilingual WebUI static files.
//
//go:embed index.html wxagd.svg style.css glass.css lake.webp i18n.js app.js stargraph.js stickers.js native.js tasks.js memory.js usage.js
var Assets embed.FS
