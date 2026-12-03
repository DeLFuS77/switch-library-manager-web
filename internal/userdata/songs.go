package userdata

import (
	"encoding/json"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
)

const (
	SONGS_FILENAME = "jukebox-favorites.json"
	// at most this many songs a user keeps, and this long a key or a name
	maxSongs    = 5000
	maxSongText = 600
)

// Song is a song of a game a user likes in the jukebox.
type Song struct {
	TitleID string `json:"titleId"`
	// Key names the song in the game for good (jukebox.Track.Key)
	Key string `json:"key"`
	// Name is the name of the song, to list it without reading the game again
	Name  string    `json:"name,omitempty"`
	Added time.Time `json:"added"`
}

// SongStore are the favourite songs of each user, saved in the data folder.
type SongStore struct {
	mutex sync.Mutex
	path  string
	// by user, in the order they were added
	users map[string][]Song
}

// LoadSongs reads the favourite songs saved at path.
func LoadSongs(path string) *SongStore {
	store := &SongStore{path: path}
	store.Reload()
	return store
}

// Reload reads the songs again, also after a backup was restored.
func (s *SongStore) Reload() {
	users := map[string][]Song{}
	if data, ok := durable.ReadStore(s.path); ok {
		durable.ParseStore(s.path, data, &users)
	}
	if users == nil {
		users = map[string][]Song{}
	}
	s.mutex.Lock()
	s.users = users
	s.mutex.Unlock()
}

// All are the favourite songs of a user, a copy.
func (s *SongStore) All(user string) []Song {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return append([]Song(nil), s.users[user]...)
}

// Of are the keys of the favourite songs of a user in a game.
func (s *SongStore) Of(user string, titleID string) map[string]bool {
	titleID = strings.ToUpper(titleID)
	s.mutex.Lock()
	defer s.mutex.Unlock()
	keys := map[string]bool{}
	for _, song := range s.users[user] {
		if song.TitleID == titleID {
			keys[song.Key] = true
		}
	}
	return keys
}

// ValidSong tells whether a key and a name may be kept.
func ValidSong(key string, name string) bool {
	return key != "" && len(key) <= maxSongText && len(name) <= maxSongText && utf8.ValidString(key) && utf8.ValidString(name)
}

// Set marks a song of a game as a favourite of a user, or not.
func (s *SongStore) Set(user string, titleID string, key string, name string, on bool) error {
	titleID = strings.ToUpper(titleID)
	s.mutex.Lock()
	defer s.mutex.Unlock()
	songs := s.users[user]
	kept := songs[:0:0]
	found := false
	for _, song := range songs {
		if song.TitleID == titleID && song.Key == key {
			found = true
			if !on {
				continue
			}
		}
		kept = append(kept, song)
	}
	if on && !found {
		if len(kept) >= maxSongs {
			kept = kept[1:]
		}
		kept = append(kept, Song{TitleID: titleID, Key: key, Name: name, Added: time.Now()})
	}
	if found == on {
		return nil
	}
	if len(kept) == 0 {
		delete(s.users, user)
	} else {
		s.users[user] = kept
	}
	data, err := json.Marshal(s.users)
	if err != nil {
		return err
	}
	return durable.WriteFile(s.path, data)
}
