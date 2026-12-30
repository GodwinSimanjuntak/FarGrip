package privacy

import (
	"fargrip/internal/config"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/config/configfile_test.go

// save menulis c utuh ke config.json uji. Program sungguhan menyimpan lewat ConfigDisk miliknya.
func saveConfig(c *config.Config) { new(config.ConfigDisk).Save(c) }
