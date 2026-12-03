package jukebox

import (
	"context"
	"strings"
	"time"
)

// lookOnly is the track of a job that only looks for the music of a game, without making a track.
const lookOnly = -3

// Looking is how far the look at the games not looked at yet has gone.
type Looking struct {
	Running bool `json:"running"`
	Done    int  `json:"done"`
	Total   int  `json:"total"`
}

// Looking tells how far the look at the games not looked at yet has gone.
func (m *Manager) Looking() Looking {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.looking
}

// LookAll looks, one after another, for the music of the games that were never looked at, so the
// games without music are known; the songs to play go first. It does nothing while it already runs.
func (m *Manager) LookAll(titleIDs []string) {
	if !m.tools().Ready() {
		return
	}
	var todo []string
	for _, id := range titleIDs {
		if ValidTitleID(id) && m.readInfo(id) == nil {
			todo = append(todo, id)
		}
	}
	m.mu.Lock()
	if m.looking.Running || len(todo) == 0 {
		m.mu.Unlock()
		return
	}
	m.looking = Looking{Running: true, Total: len(todo)}
	m.mu.Unlock()
	go func() {
		defer func() {
			m.mu.Lock()
			m.looking.Running = false
			m.mu.Unlock()
		}()
		for _, id := range todo {
			m.lookOne(id)
			m.mu.Lock()
			m.looking.Done++
			m.mu.Unlock()
		}
	}()
}

// lookOne looks for the music of a game, after the jobs of the songs to play.
func (m *Manager) lookOne(titleID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	key := jobKey(titleID, lookOnly)
	m.mu.Lock()
	if _, ok := m.jobs[key]; ok {
		m.mu.Unlock()
		return
	}
	m.jobs[key] = cancel
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.jobs, key)
		m.mu.Unlock()
	}()
	for m.waiting.Load() > 0 || m.Busy != nil && m.Busy() {
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return
		}
	}
	m.waiting.Add(1)
	select {
	case m.sem <- struct{}{}:
		m.waiting.Add(-1)
	case <-ctx.Done():
		m.waiting.Add(-1)
		return
	}
	defer func() { <-m.sem }()
	if m.readInfo(titleID) == nil {
		m.work(ctx, titleID, lookOnly)
	}
}

// Causes of a game without music, from its biggest files: what the jukebox does not read yet.
const (
	CauseUnknown = "unknown"
	// the game has no files of its own to read
	CauseNoFiles = "nofiles"
)

// NoMusicCause tells why the music of a game that was looked at was not found ("" when it has
// music, is still being looked at or could not be opened).
func NoMusicCause(info *Info) string {
	if info == nil || info.Error != "" || info.More || info.Current() != nil {
		return ""
	}
	if len(info.Unread) == 0 {
		return CauseNoFiles
	}
	for _, u := range info.Unread {
		if strings.HasPrefix(u.Note, "Unreal Engine") || u.Note == "Unity" || u.Note == "FromSoftware" {
			return u.Note
		}
	}
	return CauseUnknown
}
