package service

import (
	"log"

	"fargrip/internal/migrate"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

const userAppMutex = `Global\FarGripUserApp`

var userAppHandle windows.Handle

// MarkUserHost: aplikasi / host milik pengguna sedang jalan (layanan tidak perlu menjalankan host SYSTEM).
func MarkUserHost() {
	migrate.HoldMutex(migrate.OldUserAppMutex)
	if h, err := windows.CreateMutex(nil, false, winapi.Utf16(userAppMutex)); err == nil || err == windows.ERROR_ALREADY_EXISTS {
		userAppHandle = h
	} else {
		log.Printf("penanda aplikasi: %v", err)
	}
}

// UserHostRunning: ada aplikasi / host FarGrip milik pengguna yang sedang jalan (dicek layanan).
func UserHostRunning() bool {
	return migrate.MutexExists(userAppMutex) || migrate.MutexExists(migrate.OldUserAppMutex)
}
