//go:build linux

package edc

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReadLinuxCheckBonds(t *testing.T) {
	root := t.TempDir()
	write := func(path, value string) {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("bond1/bonding/slaves", "em3 em4")
	write("bond1/bonding/mode", "active-backup 1")
	write("bond1/bonding/active_slave", "em4")
	write("bond1/speed", "1000")
	write("em3/bonding_slave/mii_status", "up")
	write("em3/speed", "100")
	write("em4/bonding_slave/mii_status", "up")
	write("em4/speed", "1000")
	write("bond0/bonding/slaves", "em1")
	write("em1/bonding_slave/mii_status", "down")
	write("em1/speed", "-1")
	write("eno1/speed", "1000")

	want := []checkBond{
		{Name: "bond0", Slaves: []checkBondSlave{{Name: "em1", MII: "down"}}},
		{Name: "bond1", Mode: "active-backup", Active: "em4", Mbps: 1000, Slaves: []checkBondSlave{{Name: "em3", MII: "up", Mbps: 100}, {Name: "em4", MII: "up", Mbps: 1000}}},
	}
	if got := readLinuxCheckBonds(root); !reflect.DeepEqual(got, want) {
		t.Fatalf("bonds = %+v, want %+v", got, want)
	}
}
