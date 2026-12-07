package testfence

import (
	"fmt"
	"os"
	"slices"

	"github.com/godbus/dbus/v5"
	"github.com/zalando/go-keyring"
)

const DeadSessionBus = "unix:path=/nonexistent/figaro-tests-have-no-session-bus"

const NoBrowser = "true"

var inheritedVault = []string{"FIGARO_HUSH_DIR", "FIGARO_HUSH_PASSPHRASE"}

var inheritedCaller = []string{"FIGARO_ARIA", "FIGARO_CALLER", "FIGARO_NO_BIND"}

var inheritedLayers = []string{"FIGARO_CONFIG_BASE", "FIGARO_CONFIG_DIR"}

func Install() {
	if err := os.Setenv("DBUS_SESSION_BUS_ADDRESS", DeadSessionBus); err != nil {
		panic(err)
	}
	if err := os.Setenv("BROWSER", NoBrowser); err != nil {
		panic(err)
	}
	if err := os.Setenv("FIGARO_NO_BROWSER", "1"); err != nil {
		panic(err)
	}
	if err := os.Setenv("FIGARO_NO_ANGELUS_SCOPE", "1"); err != nil {
		panic(err)
	}
	if err := os.Setenv("HUSH_NO_AGENT_SCOPE", "1"); err != nil {
		panic(err)
	}
	inherited := slices.Concat(inheritedVault, inheritedCaller)
	if os.Getenv("FIGARO_CONFIG_BASE") != "" {
		inherited = append(inherited, inheritedLayers...)
	}
	for _, k := range inherited {
		if err := os.Unsetenv(k); err != nil {
			panic(err)
		}
	}
	keyring.MockInit()
}

func Sealed() error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil
	}
	conn.Close()
	return fmt.Errorf("a session bus answers at DBUS_SESSION_BUS_ADDRESS=%q, so the OS keyring is reachable", os.Getenv("DBUS_SESSION_BUS_ADDRESS"))
}
