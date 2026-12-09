package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The inventory of a console is decoded once while its file stays the same; each read gives a
// copy of its own, and a file the app writes, or another one, is read again.
func TestNetInventoryIsReadOnceUntilItChanges(t *testing.T) {
	web := newTestWeb(t)
	keyId := "0123456789abcdef"
	write := func(inventory netInventory) {
		data, err := json.Marshal(inventory)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(web.dataFolder, netInventoryFolder), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(web.netInventoryPath(keyId), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(netInventory{KeyId: keyId, Items: []netInventoryItem{{TitleId: "0100000000010000", Type: "game"}}})

	first, ok := web.readNetInventory(keyId)
	if !ok || len(first.Items) != 1 {
		t.Fatalf("inventory: %+v %v", first, ok)
	}
	// a caller changing its copy changes nothing of the next read
	first.Items[0].TitleId = "changed"
	first.Items = first.Items[:0]
	second, ok := web.readNetInventory(keyId)
	if !ok || len(second.Items) != 1 || second.Items[0].TitleId != "0100000000010000" {
		t.Fatalf("the copy changed what was kept: %+v", second)
	}
	if _, kept := web.netInventoryFiles.get(web.netInventoryPath(keyId), mustStat(t, web.netInventoryPath(keyId))); !kept {
		t.Fatal("the inventory read is kept")
	}

	// the app removes a game from it: read again, even if the time of the file did not change
	if err := web.netInventoryDrop(keyId, netGamePrefix("0100000000010000")); err != nil {
		t.Fatal(err)
	}
	if third, ok := web.readNetInventory(keyId); !ok || len(third.Items) != 0 {
		t.Fatalf("after the app wrote it: %+v", third)
	}

	// written by something else, bigger
	write(netInventory{KeyId: keyId, Items: []netInventoryItem{{TitleId: "0100000000020000", Type: "game"}, {TitleId: "0100000000030000", Type: "game"}}})
	if fourth, ok := web.readNetInventory(keyId); !ok || len(fourth.Items) != 2 {
		t.Fatalf("a new file: %+v", fourth)
	}
	// of another console
	write(netInventory{KeyId: "fedcba9876543210"})
	if _, ok := web.readNetInventory(keyId); ok {
		t.Fatal("the inventory of another console is not taken")
	}
}
