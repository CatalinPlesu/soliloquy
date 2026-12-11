package web

import (
	"context"
	"regexp"
	"sort"
	"strings"

	"github.com/skorokithakis/soliloquy/internal/db"
)

// A board, or project, is a [name] prefix on thread titles. Nothing about it
// is stored.

// boardScanLimit bounds the threads read when grouping or filtering by board.
const boardScanLimit = 1000

var boardPrefix = regexp.MustCompile(`^\[([^\]]+)\]`)

// boardOf returns the lower-cased [board] prefix of a title, or "".
func boardOf(title string) string {
	match := boardPrefix.FindStringSubmatch(title)
	if match == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(match[1]))
}

type board struct {
	Board   string `json:"board"`
	Threads int    `json:"threads"`
}

// boards lists the boards in use, by name.
func (s *Server) boards(ctx context.Context) ([]board, error) {
	threads, err := s.db.ListThreads(ctx, 0, boardScanLimit, 0, db.ThreadOrderActive)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, thread := range threads {
		if name := boardOf(thread.Title); name != "" {
			counts[name]++
		}
	}
	list := []board{}
	for name, count := range counts {
		list = append(list, board{Board: name, Threads: count})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Board < list[j].Board })
	return list, nil
}

// boardThreads returns the threads of one board, or all threads when name is
// empty.
func (s *Server) boardThreads(ctx context.Context, viewerID int64, name string, order db.ThreadOrder) ([]db.Thread, error) {
	threads, err := s.db.ListThreads(ctx, viewerID, boardScanLimit, 0, order)
	if err != nil || name == "" {
		return threads, err
	}
	matching := []db.Thread{}
	for _, thread := range threads {
		if boardOf(thread.Title) == name {
			matching = append(matching, thread)
		}
	}
	return matching, nil
}

// Project is the board a thread's title puts it in, or "" for none. A title
// that is only a prefix counts as none, so it stays readable as a title.
func (t threadView) Project() string {
	if strings.TrimSpace(boardPrefix.ReplaceAllString(t.Title, "")) == "" {
		return ""
	}
	return boardOf(t.Title)
}

// ProjectLabel is the [name] prefix as the author wrote it.
func (t threadView) ProjectLabel() string {
	return boardPrefix.FindString(t.Title)
}

// Heading is the title without the prefix that is shown as the project link.
func (t threadView) Heading() string {
	if t.Project() == "" {
		return t.Title
	}
	return strings.TrimSpace(strings.TrimPrefix(t.Title, t.ProjectLabel()))
}
