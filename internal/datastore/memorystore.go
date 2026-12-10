/*
Copyright 2026 The Arcology Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package datastore

import (
	"context"
	"fmt"
	"sync"
)

// MemoryBackupStore is an in-memory BackupStore for tests and for M4 before durable storage exists.
type MemoryBackupStore struct {
	mu sync.Mutex
	m  map[string]Backup
}

var _ BackupStore = (*MemoryBackupStore)(nil)

// Put stores a backup under id.
func (s *MemoryBackupStore) Put(_ context.Context, id string, b Backup) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]Backup{}
	}
	s.m[id] = b
	return nil
}

// Get returns the backup stored under id.
func (s *MemoryBackupStore) Get(_ context.Context, id string) (Backup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.m[id]
	if !ok {
		return Backup{}, fmt.Errorf("backup %q not found", id)
	}
	return b, nil
}
