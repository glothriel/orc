// Package bwitem is the Bitwarden item model and the <item>/<field> lookup
// shared by the bwserve and bwcli plugins.
package bwitem

import (
	"errors"
	"fmt"
	"strings"
)

// Field is a custom field of an item.
type Field struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Item is a vault item as `bw` and `bw serve` print it as JSON.
type Item struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Notes string `json:"notes"`
	Login struct {
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"login"`
	Fields []Field `json:"fields"`
}

// ParseKey splits <item>/<field> at the last "/", so an item name may
// contain "/". ref is the full ref (for example "bwcli:<key>"); it names the
// ref in the error.
func ParseKey(ref, key string) (item, field string, err error) {
	i := strings.LastIndex(key, "/")
	if i <= 0 || i == len(key)-1 {
		return "", "", fmt.Errorf("%s: want %s<item>/<field>", ref, refPrefix(ref, key))
	}
	return key[:i], key[i+1:], nil
}

// refPrefix returns the "<store>:" part of ref.
func refPrefix(ref, key string) string {
	return strings.TrimSuffix(ref, key)
}

// TOTP fetches the current totp code of an item. ok is false when the item
// has none.
type TOTP func() (code string, ok bool, err error)

// Value reads field of the item: username, password, notes, totp or the
// name of a custom field. A missing or empty value is an error naming ref.
// totp is called for the field "totp" only; nil means no totp is available.
func (it *Item) Value(ref, field string, totp TOTP) (string, error) {
	var v string
	switch field {
	case "username":
		v = it.Login.Username
	case "password":
		v = it.Login.Password
	case "notes":
		v = it.Notes
	case "totp":
		var code string
		var ok bool
		if totp != nil {
			var err error
			if code, ok, err = totp(); err != nil {
				return "", fmt.Errorf("%s: %w", ref, err)
			}
		}
		if !ok || code == "" {
			return "", fmt.Errorf("%s: the item has no totp", ref)
		}
		return code, nil
	default:
		found := false
		for _, f := range it.Fields {
			if f.Name == field {
				v, found = f.Value, true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("%s: the item has no field %q", ref, field)
		}
	}
	if v == "" {
		return "", fmt.Errorf("%s: the field is empty", ref)
	}
	return v, nil
}

// PickByName returns the one item whose name is exactly name. Zero or
// several matches are an error.
func PickByName(items []Item, name string) (*Item, error) {
	var match []*Item
	for i := range items {
		if items[i].Name == name {
			match = append(match, &items[i])
		}
	}
	switch len(match) {
	case 0:
		return nil, errors.New("no item with that id or name")
	case 1:
		return match[0], nil
	}
	return nil, fmt.Errorf("%d items have that name", len(match))
}
