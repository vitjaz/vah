// Package spine implements the SpineTree: an ordered tree of work scopes whose
// just-in-time projection is the model context.
package spine

import (
	"errors"
	"fmt"
	"strings"

	"vah/internal/provider"
)

var (
	ErrRootScope   = errors.New("the root scope cannot be closed or narrowed; open a child scope first")
	ErrEmptyResult = errors.New("result must be non-empty")
	ErrEmptyTask   = errors.New("goal must be non-empty")
)

type Kind int

const (
	KindMessage Kind = iota
	KindScope
)

type Item struct {
	Kind  Kind
	Msg   *provider.Message
	Scope *Scope
}

type Scope struct {
	ID     string
	Parent *Scope
	Task   string
	Result string
	Closed bool
	Items  []Item
}

type Tree struct {
	Root *Scope
	seq  int
}

// New creates a tree with a root scope carrying the session task.
func New(rootTask string) *Tree {
	return &Tree{Root: &Scope{ID: "root", Task: rootTask}}
}

// Active returns the innermost open scope (Root if no scope is open).
func (t *Tree) Active() *Scope {
	s := t.Root
	for {
		var child *Scope
		for i := len(s.Items) - 1; i >= 0; i-- {
			it := s.Items[i]
			if it.Kind == KindScope && !it.Scope.Closed {
				child = it.Scope
				break
			}
		}
		if child == nil {
			return s
		}
		s = child
	}
}

// Append adds a message to the active scope.
func (t *Tree) Append(m provider.Message) {
	mm := m
	active := t.Active()
	active.Items = append(active.Items, Item{Kind: KindMessage, Msg: &mm})
}

// Open enters a child scope of the active scope.
func (t *Tree) Open(task string) (*Scope, error) {
	if strings.TrimSpace(task) == "" {
		return nil, ErrEmptyTask
	}
	parent := t.Active()
	return t.openUnder(parent, task), nil
}

func (t *Tree) openUnder(parent *Scope, task string) *Scope {
	t.seq++
	s := &Scope{ID: fmt.Sprintf("s%d", t.seq), Parent: parent, Task: strings.TrimSpace(task)}
	parent.Items = append(parent.Items, Item{Kind: KindScope, Scope: s})
	return s
}

// Close completes the active scope with result.
func (t *Tree) Close(result string) (*Scope, error) {
	s := t.Active()
	if s == t.Root {
		return nil, ErrRootScope
	}
	if strings.TrimSpace(result) == "" {
		return nil, ErrEmptyResult
	}
	s.Result = strings.TrimSpace(result)
	s.Closed = true
	return s, nil
}

// Next completes the active scope and opens a sibling scope under the same parent.
func (t *Tree) Next(result, task string) (*Scope, error) {
	s := t.Active()
	if s == t.Root {
		return nil, ErrRootScope
	}
	if strings.TrimSpace(result) == "" {
		return nil, ErrEmptyResult
	}
	if strings.TrimSpace(task) == "" {
		return nil, ErrEmptyTask
	}
	parent := s.Parent
	s.Result = strings.TrimSpace(result)
	s.Closed = true
	return t.openUnder(parent, task), nil
}

// Compile projects the tree into the model context: local messages verbatim,
// open scopes as their goal descriptor plus unfinished content, closed scopes as
// their returned result only.
func (t *Tree) Compile() []provider.Message {
	var out []provider.Message
	t.compileInto(t.Root, &out)
	return out
}

func (t *Tree) compileInto(s *Scope, out *[]provider.Message) {
	if s.Closed {
		*out = append(*out, MemoryMessage(s.ID, s.Result))
		return
	}
	if s != t.Root {
		*out = append(*out, NodeMessage(s.ID, s.Task))
	}
	for _, it := range s.Items {
		if it.Kind == KindMessage {
			*out = append(*out, *it.Msg)
		} else {
			t.compileInto(it.Scope, out)
		}
	}
}

func NodeMessage(id, goal string) provider.Message {
	return provider.Message{Role: "user", Content: fmt.Sprintf("<spine_node id=%q>\ngoal: %s\n</spine_node>", id, goal)}
}

func MemoryMessage(id, result string) provider.Message {
	return provider.Message{Role: "user", Content: fmt.Sprintf("<spine_memory id=%q>\n%s\n</spine_memory>", id, result)}
}

// OpenPath returns ids of open scopes from root-exclusive to active.
func (t *Tree) OpenPath() []string {
	var chain []*Scope
	for s := t.Active(); s != nil && s != t.Root; s = s.Parent {
		chain = append(chain, s)
	}
	// reverse
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	ids := make([]string, len(chain))
	for i, s := range chain {
		ids[i] = s.ID
	}
	return ids
}

// Scopes returns every scope except root in creation order (for UI / stats).
func (t *Tree) Scopes() []*Scope {
	var out []*Scope
	var walk func(s *Scope)
	walk = func(s *Scope) {
		for _, it := range s.Items {
			if it.Kind == KindScope {
				out = append(out, it.Scope)
				walk(it.Scope)
			}
		}
	}
	walk(t.Root)
	return out
}
