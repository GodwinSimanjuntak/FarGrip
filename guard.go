package main

import (
	"log"
	"runtime/debug"
)

// guard dipasang dengan defer di penangan pesan dari jaringan: panic di satu pesan dicatat,
// bukan mematikan seluruh proses (host, hub, atau agen SYSTEM).
func guard(where string) {
	if r := recover(); r != nil {
		log.Printf("panic di %s: %v\n%s", where, r, debug.Stack())
	}
}
