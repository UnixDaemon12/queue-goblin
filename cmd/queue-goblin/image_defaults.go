package main

import "fmt"

// The container image (Dockerfile) sets QUEUE_GOBLIN_IMAGE_DEFAULTS=1 in
// place of setting its listen address, data directory and master key file
// as QUEUE_GOBLIN_* variables. The binary applies them only when nothing
// sets the setting, under either name, so an image default is never a
// value the user set: a compose file that sets one under its old name,
// from before the rename to Queue Goblin, does not conflict with it.

const imageDefaultsName = "QUEUE_GOBLIN_IMAGE_DEFAULTS"

// imageDefaults are the container image's settings, by name.
var imageDefaults = map[string]string{
	"QUEUE_GOBLIN_LISTEN":          ":8484",
	"QUEUE_GOBLIN_DATA_DIR":        "/data",
	"QUEUE_GOBLIN_MASTER_KEY_FILE": "/keys/master.key",
}

// imageEnv is getenv with the image defaults for a setting getenv gives
// as unset or empty, when QUEUE_GOBLIN_IMAGE_DEFAULTS is 1. Unset or empty
// means no defaults; any other value is refused.
func imageEnv(getenv func(string) string) (func(string) string, error) {
	switch getenv(imageDefaultsName) {
	case "":
		return getenv, nil
	case "1":
	default:
		return nil, fmt.Errorf("%s must be 1 or unset; the container image sets it, so remove it from your settings", imageDefaultsName)
	}
	return func(name string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return imageDefaults[name]
	}, nil
}
