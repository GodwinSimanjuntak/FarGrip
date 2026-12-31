// Package web holds the pages of the hub and the app. They are embedded in the program.
package web

import "embed"

// A page or picture of a new kind has to be added here. TestEverythingIsEmbedded fails until it is.
//
//go:embed *.css *.html *.ico *.js *.png *.svg *.txt *.webp *.woff2 situs vendor
var FS embed.FS
