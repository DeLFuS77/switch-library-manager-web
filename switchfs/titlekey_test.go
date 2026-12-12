package switchfs

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestMissingTitleKey(t *testing.T) {
	initNszKeys(t, "")
	folder := t.TempDir()
	game := makeProgramNca(t, gameData(0x40000), 3, "")
	licensed := makeProgramNca(t, gameData(0x40000), 3, testRightsId)
	write := func(name string, names []string, files [][]byte) string {
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, makePFS0(pfs0Magic, names, files), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	withTicket, _ := writeTestNsp(t, folder)
	if missing, err := MissingTitleKey(withTicket); err != nil || missing != "" {
		t.Fatalf("its ticket has the key: %q %v", missing, err)
	}
	plain := write("Plain.nsp", []string{contentName(game, ".nca")}, [][]byte{game})
	if missing, err := MissingTitleKey(plain); err != nil || missing != "" {
		t.Fatalf("no rights ID, no key needed: %q %v", missing, err)
	}
	without := write("Without.nsp", []string{contentName(licensed, ".nca")}, [][]byte{licensed})
	if missing, err := MissingTitleKey(without); err != nil || missing != testRightsId {
		t.Fatalf("no ticket and no title.keys: %q %v", missing, err)
	}

	// the key in title.keys is enough
	initNszKeys(t, testRightsId+" = 00112233445566778899aabbccddeeff\n")
	if missing, err := MissingTitleKey(without); err != nil || missing != "" {
		t.Fatalf("title.keys has it: %q %v", missing, err)
	}
}

// The title keys of the common tickets of a game come out by their rights ID, as title.keys
// writes them.
func TestTicketTitleKeys(t *testing.T) {
	rightsId := "0100000000010000000000000000000a"
	ticket := makeTicket(rightsId)
	path := filepath.Join(t.TempDir(), "game.nsp")
	if err := os.WriteFile(path, makePFS0(pfs0Magic, []string{rightsId + ".tik", "x.nca"}, [][]byte{ticket, make([]byte, 0x10)}), 0o644); err != nil {
		t.Fatal(err)
	}
	keys, err := TicketTitleKeys(path)
	if err != nil || len(keys) != 1 || keys[rightsId] != hex.EncodeToString(ticket[0x180:0x190]) {
		t.Fatalf("the title keys: %v %v", keys, err)
	}
}

// A personalized ticket is told apart, unless a common ticket of the file covers the same
// content; a common ticket alone is not personal.
func TestPersonalTickets(t *testing.T) {
	personalId := "0100000000010000000000000000000b"
	coveredId := "0100000000010000000000000000000c"
	personal := makeTicket(personalId)
	personal[0x140+0x141] = 1
	coveredPersonal := makeTicket(coveredId)
	coveredPersonal[0x140+0x141] = 1
	common := makeTicket(coveredId)
	path := filepath.Join(t.TempDir(), "game.nsp")
	names := []string{personalId + ".tik", coveredId + ".tik", "other.tik", "x.nca"}
	if err := os.WriteFile(path, makePFS0(pfs0Magic, names, [][]byte{personal, coveredPersonal, common, make([]byte, 0x10)}), 0o644); err != nil {
		t.Fatal(err)
	}
	ids, err := PersonalTickets(path)
	if err != nil || len(ids) != 1 || ids[0] != personalId {
		t.Fatalf("the personal tickets: %v %v", ids, err)
	}
	// the common tickets keep working as before: the personal one gives no title key
	keys, err := TicketTitleKeys(path)
	if err != nil || len(keys) != 1 || keys[coveredId] == "" {
		t.Fatalf("the title keys: %v %v", keys, err)
	}
}
