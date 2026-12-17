package main

import "sync"

type UserConfig struct {
	Scope string
	Write bool
}

type UserLookup struct {
	mu    sync.RWMutex
	users map[string]UserConfig
}

var userLookup = &UserLookup{
	users: make(map[string]UserConfig),
}

// Get returns the UserConfig for a username (and whether it was found).
func (l *UserLookup) Get(username string) (UserConfig, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	cfg, ok := l.users[username]
	return cfg, ok
}

// Replace atomically clears the old lookup and sets the new mapping.
func (l *UserLookup) Replace(next map[string]UserConfig) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.users = next
}