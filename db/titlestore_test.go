package db

import (
	"fmt"
	"os"
	"runtime"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func storeTitles(count int) *SwitchTitlesDB {
	switchDB := &SwitchTitlesDB{TitlesMap: map[string]*SwitchTitle{}, Versions: map[string]map[int]string{"0100000000010": {65536: "2021-01-01"}}}
	for i := 0; i < count; i++ {
		prefix := fmt.Sprintf("0100%09X", i)
		switchDB.TitlesMap[prefix] = &SwitchTitle{
			Attributes: TitleAttributes{Id: prefix + "000", Name: fmt.Sprintf("Game %d", i), Publisher: "Publisher", Region: "US", ReleaseDate: 20200101},
			Updates:    map[int]string{65536: "2021-01-01"},
			Dlc:        map[string]TitleAttributes{prefix + "001": {Id: prefix + "001", Name: fmt.Sprintf("Game %d DLC", i)}},
		}
	}
	return switchDB
}

// The titles are read back as they were stored, and a stored value cut short is not taken.
func TestTitleStoreLoadsWhatItSaved(t *testing.T) {
	store, err := OpenTitleStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	saved := storeTitles(500)
	if err := store.SaveTitles("stamp", saved, map[string]TitleDetails{}); err != nil {
		t.Fatal(err)
	}
	loaded, ok := store.LoadTitles("stamp")
	if !ok || len(loaded.TitlesMap) != 500 || loaded.TitlesMap["0100000000007"].Attributes.Name != "Game 7" ||
		loaded.TitlesMap["0100000000007"].Dlc["0100000000007001"].Name != "Game 7 DLC" || loaded.Versions["0100000000010"][65536] != "2021-01-01" {
		t.Fatalf("loaded: %v", ok)
	}
	if _, ok := store.LoadTitles("another stamp"); ok {
		t.Fatal("titles made from other files are not taken")
	}

	// the stored value cut short
	err = store.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(storeInfoBucket))
		data := bucket.Get([]byte(storeCoreKey + "-data"))
		return bucket.Put([]byte(storeCoreKey+"-data"), append([]byte(nil), data[:len(data)-8]...))
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := store.LoadTitles("stamp"); ok {
		t.Fatal("a stored value cut short is not taken")
	}
}

// How much memory loading the titles takes. Run with SLM_STORE_MEMORY=1.
func TestTitleStoreLoadMemory(t *testing.T) {
	if os.Getenv("SLM_STORE_MEMORY") == "" {
		t.Skip("set SLM_STORE_MEMORY=1")
	}
	store, err := OpenTitleStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SaveTitles("stamp", storeTitles(30000), map[string]TitleDetails{}); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, ok := store.LoadTitles("stamp"); !ok {
		t.Fatal("not loaded")
	}
	runtime.ReadMemStats(&after)
	t.Logf("loading 30000 titles allocated %d MB", (after.TotalAlloc-before.TotalAlloc)>>20)
}
