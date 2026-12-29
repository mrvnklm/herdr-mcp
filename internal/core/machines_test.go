package core

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// Only machines the operator named are reached; every other form of address
// still stops before hc.
func TestOnlyAllowedMachinesAreReached(t *testing.T) {
	var calls [][]string
	client := NewWithRunner(recordingRunner(`{"address":"laptop/t9"}`, &calls), "laptop")
	ctx := context.Background()
	for _, address := range []string{"vps/t1", "/t1", "laptop/", "laptop/review", "laptop/t1;id", "vps/laptop/t1", "laptop/laptop/t1", "Laptop/t1"} {
		if _, err := client.Get(ctx, address); err == nil {
			t.Fatalf("get %q accepted", address)
		}
		if _, err := client.Send(ctx, address, "x", "idle"); err == nil {
			t.Fatalf("send %q accepted", address)
		}
		if _, err := client.Wait(ctx, address, time.Second); err == nil {
			t.Fatalf("wait %q accepted", address)
		}
	}
	if _, err := client.Run(ctx, "vps", "/work", nil, "zsh"); err == nil {
		t.Fatal("run on another machine accepted")
	}
	if len(calls) != 0 {
		t.Fatalf("reached hc: %q", calls)
	}
	if _, err := client.Get(ctx, "laptop/t1"); err != nil {
		t.Fatal(err)
	}
	if address, err := client.Run(ctx, "laptop", "/work", []string{"a=1"}, "zsh"); err != nil || address != "laptop/t9" {
		t.Fatalf("address = %q, err = %v", address, err)
	}
	want := [][]string{
		{"get", "--json", "--", "laptop/t1"},
		{"run", "--json", "--bg", "--keep", "--no-parent", "--cwd", "/work", "--on", "laptop", "--label", "a=1", "--", "zsh"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %q", calls)
	}
}

// hc lists every machine it knows; only allowed ones come through, and one
// that hc does not know is reported instead of missing.
func TestListKeepsToAllowedMachines(t *testing.T) {
	var calls [][]string
	client := NewWithRunner(recordingRunner(`{"machines":[{"name":"vps","state":"connected"},{"name":"laptop","state":"unreachable","why":"no answer"}],
		"terminals":[{"address":"t1"},{"address":"vps/t2"},{"address":"laptop/t3"},{"address":"review"}]}`, &calls), "laptop", "tower")
	listing, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var addresses []string
	for _, entry := range listing.Terminals {
		addresses = append(addresses, entry.Address)
	}
	if !reflect.DeepEqual(addresses, []string{"t1", "laptop/t3"}) {
		t.Fatalf("addresses = %q", addresses)
	}
	if want := []Machine{{"laptop", "unreachable"}, {"tower", "not added to hc"}}; !reflect.DeepEqual(listing.Machines, want) {
		t.Fatalf("machines = %+v", listing.Machines)
	}
}

func TestMachineOfAnAddress(t *testing.T) {
	for address, want := range map[string]string{"t1": "", "laptop/t1": "laptop"} {
		if got := MachineOf(address); got != want {
			t.Fatalf("MachineOf(%q) = %q", address, got)
		}
	}
}
