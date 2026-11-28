package web

import "embed"

// StaticFS embeds all static CSS and JavaScript files directly into the compiled Go binary.
//
//go:embed static/*
var StaticFS embed.FS
