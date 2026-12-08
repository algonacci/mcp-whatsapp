package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var profileNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func selectProfile(cfg Config, args []string) (Config, []string, error) {
	if len(args) == 0 {
		return cfg, args, nil
	}
	var name string
	switch {
	case args[0] == "--profile":
		if len(args) < 2 {
			return cfg, nil, fmt.Errorf("--profile needs a name")
		}
		name, args = args[1], args[2:]
	case strings.HasPrefix(args[0], "--profile="):
		name, args = strings.TrimPrefix(args[0], "--profile="), args[1:]
	default:
		return cfg, args, nil
	}
	if !profileNamePattern.MatchString(name) {
		return cfg, nil, fmt.Errorf("profile names use 1–32 lowercase letters, digits, underscores or hyphens, starting with a letter or digit")
	}
	parent := filepath.Join(cfg.StoreDir, "profiles")
	path := filepath.Join(parent, "p-"+name)
	for _, dir := range []string{parent, path} {
		info, err := os.Lstat(dir)
		if err != nil && !os.IsNotExist(err) {
			return cfg, nil, err
		}
		if err == nil && !info.IsDir() {
			return cfg, nil, fmt.Errorf("profile path must be a real directory: %s", dir)
		}
	}
	cfg.Profile, cfg.StoreDir = name, path
	return cfg, args, nil
}
