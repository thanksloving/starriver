package observe

import (
	"sync"

	"github.com/thanksloving/starriver"
)

// Log records a transition at the point it is enqueued. An unrelated
// slow observer must not leave committed tasks without their events.
type Log struct {
	mu     sync.Mutex
	events []starriver.Event
}

func NewLog(events []starriver.Event) *Log { return &Log{events: events} }

func (l *Log) append(e starriver.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

// Events returns the immutable prefix without holding a lock over I/O.
func (l *Log) Events() []starriver.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.events[:len(l.events):len(l.events)]
}
