// Package scriptplugin turns JavaScript files in plugins_dir into
// plugin.Plugin values. A script names things bare (an event type "alert",
// a node "query"); this package is the only place that gives them the
// plugin's name, so no script can produce a name outside its plugin.
package scriptplugin

import (
	"fmt"
	"regexp"
)

// pluginName is a script plugin's name: lower-case letters and digits, so a
// "<name>-" proxy prefix never reaches into another plugin's names.
var pluginName = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

// bareName is a name a script gives to one of its own things.
var bareName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

func checkBare(kind, bare string) error {
	if !bareName.MatchString(bare) {
		return fmt.Errorf("%s name %q must be lower-case letters, digits, _ and - starting with a letter", kind, bare)
	}
	return nil
}

// EventType returns "<name>.<bare>".
func EventType(name, bare string) (string, error) {
	if err := checkBare("event type", bare); err != nil {
		return "", err
	}
	return name + "." + bare, nil
}

// NodeType returns "<name>.<bare>".
func NodeType(name, bare string) (string, error) {
	if err := checkBare("node", bare); err != nil {
		return "", err
	}
	return name + "." + bare, nil
}

// Capability returns "<name>.<bare>".
func Capability(name, bare string) (string, error) {
	if err := checkBare("capability", bare); err != nil {
		return "", err
	}
	return name + "." + bare, nil
}

// Subject returns "<name>:<bare>".
func Subject(name, bare string) (string, error) {
	if bare == "" {
		return "", fmt.Errorf("subject of plugin %q is empty", name)
	}
	return name + ":" + bare, nil
}

// Proxy returns the proxy name of the key of the script's proxies: the
// plugin's own name for the key equal to it, "<name>-<key>" for any other.
func Proxy(name, key string) (string, error) {
	if key == name {
		return name, nil
	}
	if err := checkBare("proxy", key); err != nil {
		return "", err
	}
	return name + "-" + key, nil
}
