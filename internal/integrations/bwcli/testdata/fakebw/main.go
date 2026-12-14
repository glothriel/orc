// Command fakebw is a scripted stand-in for the Bitwarden CLI. FAKEBW_STATE
// names a JSON file with its state and behaviour, FAKEBW_LOG a file that gets
// one JSON line per call: the arguments and chosen environment variables.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type state struct {
	LoggedIn     bool              `json:"logged_in"`
	Password     string            `json:"password"`
	Unlocks      int               `json:"unlocks"`
	ExpireNext   bool              `json:"expire_next"`
	AlwaysLocked bool              `json:"always_locked"`
	SyncDelayMS  int               `json:"sync_delay_ms"`
	Totp         string            `json:"totp"`
	Items        []json.RawMessage `json:"items"`
}

type item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func fail(_ *state, msg string) {
	// a real bw may echo anything: leak the secrets on purpose
	fmt.Fprintf(os.Stderr, "%s session=%s secret=%s\n", msg, os.Getenv("BW_SESSION"), os.Getenv("BW_CLIENTSECRET"))
	os.Exit(1)
}

func main() {
	args := os.Args[1:]
	statePath := os.Getenv("FAKEBW_STATE")
	var st state
	b, _ := os.ReadFile(statePath)
	_ = json.Unmarshal(b, &st)
	save := func() {
		out, _ := json.Marshal(st)
		_ = os.WriteFile(statePath, out, 0o600)
	}
	entry, _ := json.Marshal(map[string]any{"args": args, "session": os.Getenv("BW_SESSION"),
		"appdata": os.Getenv("BITWARDENCLI_APPDATA_DIR"), "clientid": os.Getenv("BW_CLIENTID"), "clientsecret": os.Getenv("BW_CLIENTSECRET")})
	f, _ := os.OpenFile(os.Getenv("FAKEBW_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	_, _ = f.Write(append(entry, '\n'))
	_ = f.Close()

	switch args[0] {
	case "status":
		status := "unauthenticated"
		if st.LoggedIn {
			status = "locked"
		}
		fmt.Printf("{\"status\":%q}\n", status)
		return
	case "config":
		if st.LoggedIn {
			fail(&st, "Logout required before server config update.")
		}
		return
	case "login":
		if os.Getenv("BW_CLIENTID") != "the-client-id" || os.Getenv("BW_CLIENTSECRET") != "the-client-secret" {
			fail(&st, "Invalid API key.")
		}
		st.LoggedIn = true
		save()
		return
	case "unlock":
		if !st.LoggedIn {
			fail(&st, "You are not logged in.")
		}
		pw, _ := os.ReadFile(args[2])
		if string(pw) != st.Password {
			fail(&st, "Invalid master password.")
		}
		st.Unlocks++
		save()
		fmt.Printf("sess-%d\n", st.Unlocks)
		return
	}
	if st.AlwaysLocked || os.Getenv("BW_SESSION") != fmt.Sprintf("sess-%d", st.Unlocks) {
		fail(&st, "Vault is locked.")
	}
	if st.ExpireNext {
		st.ExpireNext = false
		st.Unlocks++
		save()
		fail(&st, "Vault is locked.")
	}
	switch {
	case args[0] == "sync":
		time.Sleep(time.Duration(st.SyncDelayMS) * time.Millisecond)
		fmt.Println("Syncing complete.")
	case args[0] == "get" && args[1] == "totp":
		fmt.Println(st.Totp)
	case args[0] == "get" && args[1] == "item":
		m := match(st, args[2])
		switch len(m) {
		case 0:
			fail(&st, "Not found.")
		case 1:
			fmt.Println(string(m[0]))
		default:
			fail(&st, "More than one result was found.")
		}
	case args[0] == "list" && args[1] == "items":
		m := match(st, args[3])
		out, _ := json.Marshal(m)
		fmt.Println(string(out))
	default:
		fail(&st, "unknown command")
	}
}

func match(st state, term string) []json.RawMessage {
	out := []json.RawMessage{}
	for _, raw := range st.Items {
		var it item
		_ = json.Unmarshal(raw, &it)
		if it.ID == term || strings.Contains(it.Name, term) {
			out = append(out, raw)
		}
	}
	return out
}
