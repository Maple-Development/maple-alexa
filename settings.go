package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

const settingsFile = "maple-alexa.env"

func loadSettings(path string) error {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimSpace(strings.TrimPrefix(lines.Text(), "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if name = strings.TrimSpace(name); !ok || name == "" {
			return fmt.Errorf("line %d of %s should look like NAME=value", number, path)
		}
		if os.Getenv(name) == "" {
			if err := os.Setenv(name, strings.Trim(strings.TrimSpace(value), `"'`)); err != nil {
				return err
			}
		}
	}
	return lines.Err()
}
