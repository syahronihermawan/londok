package app

import (
	"sync"

	"github.com/syahronihermawan/londok/internal/domain"
)

// projectList holds the configured projects, which can be replaced while
// services run, when projects are added or removed.
type projectList struct {
	mu   sync.RWMutex
	list []domain.Project
}

// all returns the current projects. The slice is never modified in place.
func (l *projectList) all() []domain.Project {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.list
}

func (l *projectList) set(projects []domain.Project) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = projects
}
