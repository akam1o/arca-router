// Package privatefile publishes local exports without replacing existing files.
package privatefile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// WriteNew stages in the destination directory. Linking the completed file
// cannot overwrite a concurrent export or follow a dangling destination link.
func WriteNew(path, label string, data []byte) (result error) {
	dir, _ := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	file, err := os.CreateTemp(dir, ".arca-"+label+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create %s file: %w", label, err)
	}
	defer func() {
		if err := os.Remove(file.Name()); err != nil {
			result = errors.Join(result, fmt.Errorf("remove temporary %s: %w", label, err))
		}
	}()
	err = file.Chmod(0600)
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("write %s file: %w", label, err)
	}
	if err := os.Link(file.Name(), path); err != nil {
		return fmt.Errorf("create %s file: %w", label, err)
	}
	return nil
}
