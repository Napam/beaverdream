package handlers

import (
	"sync"
	"time"
)

const presenceGrace = 20 * time.Second

// presence keeps visitors in first-join order through brief disconnects.
// Only the oldest open stream holds the host grant.
type presence struct {
	mu      sync.Mutex
	next    int
	open    map[string]int
	leaving map[string]*time.Timer
	order   []string
	streams []presenceStream
}

// presenceStream is one open live stream.
type presenceStream struct {
	id      int
	visitor string
}

// join records one more open stream and reports whether the visitor just
// arrived. The stream id is the handle leave takes.
func (p *presence) join(visitor string) (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next++
	id := p.next
	p.streams = append(p.streams, presenceStream{id: id, visitor: visitor})
	arrived := false
	if visitor != "" {
		if p.open == nil {
			p.open = make(map[string]int)
		}
		if timer := p.leaving[visitor]; timer != nil {
			timer.Stop()
			delete(p.leaving, visitor)
		} else if p.open[visitor] == 0 {
			p.order = append(p.order, visitor)
			arrived = true
		}
		p.open[visitor]++
	}
	return id, arrived
}

// leave drops the stream now and calls departed if the last tab's grace
// expires before the visitor reconnects.
func (p *presence) leave(id int, departed func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, stream := range p.streams {
		if stream.id != id {
			continue
		}
		p.streams = append(p.streams[:i], p.streams[i+1:]...)
		if stream.visitor == "" {
			return
		}
		p.open[stream.visitor]--
		if p.open[stream.visitor] == 0 {
			visitor := stream.visitor
			delete(p.open, visitor)
			if p.leaving == nil {
				p.leaving = make(map[string]*time.Timer)
			}
			var timer *time.Timer
			timer = time.AfterFunc(presenceGrace, func() {
				p.mu.Lock()
				if p.leaving[visitor] != timer {
					p.mu.Unlock()
					return
				}
				delete(p.leaving, visitor)
				p.drop(visitor)
				p.mu.Unlock()
				departed()
			})
			p.leaving[visitor] = timer
		}
		return
	}
}

// drop removes a visitor who left from the roster, keeping the rest in order.
func (p *presence) drop(visitor string) {
	for i, other := range p.order {
		if other == visitor {
			p.order = append(p.order[:i], p.order[i+1:]...)
			return
		}
	}
}

// host is the stream that holds the host grant: the oldest open stream, so
// exactly one page simulates the shared actors. It is zero when no stream is
// open.
func (p *presence) host() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.streams) == 0 {
		return 0
	}
	return p.streams[0].id
}

// list returns the present visitors, oldest join first.
func (p *presence) list() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.order...)
}

// here is list as one visitor's page seeds it: the present visitors in join
// order, with id appended when no stream of theirs is open yet.
func (p *presence) here(id string) []string {
	list := p.list()
	if id == "" {
		return list
	}
	for _, other := range list {
		if other == id {
			return list
		}
	}
	return append(list, id)
}
