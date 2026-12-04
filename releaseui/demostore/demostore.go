// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package demostore provides temporary storage for simulated releases.
package demostore

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/microsoft/go-infra/releaseui/runstore"
)

type entry struct {
	record *runstore.Record
	view   *runstore.View
}

// Store holds release records in memory. Its zero value is an empty store ready to use.
// Records are lost when the store is discarded or the process exits.
type Store struct {
	mu      sync.Mutex
	lastID  int
	entries map[int]entry
}

func (s *Store) Create(ctx context.Context, name string, run *runstore.State, view *runstore.View) (*runstore.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("release run name is empty")
	}
	if err := validate(run, view); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[int]entry)
	}
	s.lastID++
	record := &runstore.Record{
		ID: s.lastID, Revision: 1, Title: name, UpdatedAt: time.Now().UTC(), Run: run.Clone(),
	}
	record.Run.UpdatedAt = record.UpdatedAt
	s.entries[record.ID] = entry{record, view.Clone()}
	return cloneRecord(record), nil
}

func (s *Store) Get(ctx context.Context, id int) (*runstore.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[id]
	if !ok {
		return nil, fmt.Errorf("demo release record %d not found", id)
	}
	return cloneRecord(e.record), nil
}

func (s *Store) Update(ctx context.Context, current *runstore.Record, run *runstore.State, view *runstore.View) (*runstore.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if current == nil || current.ID <= 0 || current.Revision <= 0 {
		return nil, errors.New("current release run record is invalid")
	}
	if err := validate(run, view); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[current.ID]
	if !ok || e.record.Revision != current.Revision {
		return nil, runstore.ErrConflict
	}
	record := *e.record
	record.Revision++
	record.UpdatedAt = time.Now().UTC()
	record.Run = run.Clone()
	record.Run.UpdatedAt = record.UpdatedAt
	s.entries[record.ID] = entry{&record, view.Clone()}
	return cloneRecord(&record), nil
}

func (s *Store) GetView(ctx context.Context, id int) (*runstore.ViewRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[id]
	if !ok {
		return nil, fmt.Errorf("demo release record %d not found", id)
	}
	return viewRecord(e), nil
}

func (s *Store) QueryViews(ctx context.Context, closed bool, limit int) ([]*runstore.ViewRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 0 {
		return nil, errors.New("release query limit is negative")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var matches []entry
	for _, e := range s.entries {
		if e.record.Closed == closed {
			matches = append(matches, e)
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		a, b := matches[i].record, matches[j].record
		if a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.ID > b.ID
		}
		return a.UpdatedAt.After(b.UpdatedAt)
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	var records []*runstore.ViewRecord
	for _, e := range matches {
		records = append(records, viewRecord(e))
	}
	return records, nil
}

func validate(run *runstore.State, view *runstore.View) error {
	status, err := run.Status()
	if err != nil {
		return fmt.Errorf("invalid process run: %w", err)
	}
	if err := view.Validate(); err != nil {
		return fmt.Errorf("invalid release view: %w", err)
	}
	if view.ProcessID != run.ProcessID || view.Digest != run.Digest || view.Status != status ||
		view.Executing != run.Executing {

		return errors.New("published view does not match the execution checkpoint")
	}
	return nil
}

func cloneRecord(record *runstore.Record) *runstore.Record {
	clone := *record
	clone.Run = record.Run.Clone()
	return &clone
}

func viewRecord(e entry) *runstore.ViewRecord {
	return &runstore.ViewRecord{
		ID: e.record.ID, Revision: e.record.Revision, Title: e.record.Title,
		Closed: e.record.Closed, View: e.view.Clone(),
	}
}
