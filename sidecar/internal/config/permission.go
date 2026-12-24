package config

import "fmt"

func (c *Config) validatePermission() error {
	valid := func(level string) bool {
		return level == "" || level == "watch" || level == "ask" || level == "act"
	}
	if !valid(c.Defaults.Permission) {
		return fmt.Errorf("defaults.permission must be watch, ask or act")
	}
	for i, db := range c.Databases {
		if !valid(db.Permission) {
			return fmt.Errorf("databases[%d].permission must be watch, ask or act", i)
		}
	}
	return nil
}
