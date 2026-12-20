package migrations

import (
	"embed"
	"fmt"
	"io/fs"
)

//go:embed postgres/*.sql sqlite/*.sql
var files embed.FS

func ForDriver(driver string) (fs.FS, error) {
	migrations, err := fs.Sub(files, driver)
	if err != nil {
		return nil, fmt.Errorf("locate migration files: %w", err)
	}
	return migrations, nil
}
