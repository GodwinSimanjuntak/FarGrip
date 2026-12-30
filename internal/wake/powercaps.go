package wake

// SysPower = keadaan tidur yang ada di PC ini: sleep = S1 sampai S3, standby = Modern Standby (S0), hiber = ada berkas hibernasi.
type SysPower struct{ Sleep, Standby, Hiber bool }

// ParsePowerCaps membaca SYSTEM_POWER_CAPABILITIES (76 byte).
func ParsePowerCaps(b []byte) (p SysPower) {
	on := func(i int) bool { return i < len(b) && b[i] != 0 }
	p.Sleep = on(3) || on(4) || on(5) // S1, S2, S3
	p.Hiber = on(8)
	p.Standby = on(20) // AoAc: SetSuspendState gagal di sana
	return p
}

// ScreenSleep: PC ini hanya bisa tidur dengan mematikan layarnya; Windows lalu masuk Modern Standby sendiri.
func (p SysPower) ScreenSleep() bool { return p.Standby && !p.Sleep }
