package main

// mediaMay: bolehkah halaman sebuah jendela aplikasi memakai mikrofon atau kamera PC ini sekarang (penjaganya: mediaperm_windows.go).
// Hanya jendela sesi, yang meminjamkannya ke PC remote (web/mickam.js), dan hanya selama tidak ada sesi yang masuk ke PC ini, juga
// Terminal: yang mengendalikan PC ini dari jauh bisa membuka sesi dari sini ke PC-nya sendiri, lalu mendengar ruangan ini.
func mediaMay(session bool, controllers int) bool { return session && controllers == 0 }
