// Package shortid issues local identifiers before their records are written.
package shortid

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"sync"
)

// Pool belongs to one database writer. Include unsaved IDs so concurrent actions
// and queued observation events cannot receive the same number.
type Pool struct {
	mu   sync.Mutex
	used map[string]bool
}

func (p *Pool) Load(db *sql.DB, query string) error {
	rows, err := db.Query(query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		p.Claim(id)
	}
	return rows.Err()
}

func (p *Pool) Claim(ids ...string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.used == nil {
		p.used = make(map[string]bool)
	}
	for _, id := range ids {
		if p.used[id] {
			return false
		}
	}
	for _, id := range ids {
		p.used[id] = true
	}
	return true
}

func Random(prefix string) string {
	var b [8]byte
	rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func (p *Pool) New(prefix string) string {
	for {
		id := Random(prefix)
		if p.Claim(id) {
			return id
		}
	}
}
