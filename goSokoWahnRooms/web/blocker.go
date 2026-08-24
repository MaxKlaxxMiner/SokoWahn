// Blocker-Verwaltung des Servers: beim Level-Init startet still eine
// Hintergrund-Goroutine, die den Blocker des Levels lädt bzw. bis zur
// 3-Kisten-Stufe rechnet (Cache in temp/, gleiches Format und gleicher
// FieldCrc-Schlüssel wie goSokoWahnBrute - die Caches sind zwischen beiden
// Programmen frei tauschbar, größere Stufen generiert weiterhin brute und
// werden hier einfach mitgeladen). Der Solver wartet beim Start im Zweifel
// auf den fertigen Stand; ohne EnableBlocker (Tests, CLI) passiert nichts.
package web

import (
	"os"
	"path/filepath"
	"sync"

	"goSokoWahnRooms/blocker"
	"goSokoWahnRooms/soko"
)

// Stufen-Ziel des Hintergrundbaus (Max' Vorgabe: bis max. 3 Kisten selbst
// rechnen, alles Größere kommt aus brute-generierten Caches)
const blockerInitStages = 3

// Arbeits-Häppchen je Next-Aufruf (zwischen den Häppchen wird der
// Abbruch-Wunsch geprüft)
const blockerChunk = 65536

// Hintergrund-Zustand des Blocker-Baus; die Goroutine besitzt den Blocker
// exklusiv bis done geschlossen ist, danach ist er eingefroren (nur noch
// CheckAllowed) und darf von beliebig vielen Lesern benutzt werden
type blockerBuild struct {
	blk  *blocker.Blocker
	crc  uint64
	done chan struct{}
	stop chan struct{} // schließen = Bau abbrechen (Level-Wechsel)
}

type blockerManager struct {
	mu      sync.Mutex
	enabled bool
	current *blockerBuild
}

// schaltet die Blocker-Verwaltung ein und startet den Bau fürs aktuelle Level
func (s *Server) EnableBlocker() {
	s.blocker.mu.Lock()
	s.blocker.enabled = true
	s.blocker.mu.Unlock()
	s.mu.RLock()
	field := s.network.Field
	s.mu.RUnlock()
	s.blocker.start(field)
}

// startet den Hintergrundbau für ein Feld (Level-Init/-Wechsel); ein laufender
// Bau desselben Levels bleibt stehen, ein fremder wird abgebrochen
func (m *blockerManager) start(field *soko.Field) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.enabled {
		return
	}
	crc := uint64(field.FieldCrc())
	if m.current != nil {
		if m.current.crc == crc {
			return // gleiches Level (z.B. Snapshot-Load): Stand bleibt gültig
		}
		close(m.current.stop) // altes Level: Bau abbrechen, Goroutine räumt selbst auf
	}

	build := &blockerBuild{crc: crc, done: make(chan struct{}), stop: make(chan struct{})}
	m.current = build
	go func() {
		defer close(build.done)
		_ = os.MkdirAll("temp", 0o755)
		blk := blocker.New(field, filepath.Join("temp", blocker.CacheName(field)))
		aborted := func() bool {
			select {
			case <-build.stop:
				return true
			default:
				return false
			}
		}
		// Next endet von selbst, wenn alle Stufen fertig sind (kleines Level)
		for len(blk.GetStats().Stages) < blockerInitStages && !aborted() && blk.Next(blockerChunk) {
		}
		if blk.Creating() {
			blk.Abort() // Arbeitszustand freigeben; fertige Stufen bleiben aktiv
		}
		build.blk = blk
	}()
}

// liefert den fertigen Blocker des aktuellen Levels (nil = keiner verfügbar
// bzw. Verwaltung aus); blockiert nicht - der Aufrufer wartet über done()
func (m *blockerManager) get(crc uint64) (*blockerBuild, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.enabled || m.current == nil || m.current.crc != crc {
		return nil, false
	}
	return m.current, true
}

// liefert den Blocker eines fertigen Baus als Check-Interface (nil-sicher:
// das Interface wird nur gesetzt, wenn wirklich ein Blocker existiert)
func (b *blockerBuild) check() soko.BlockerCheck {
	if b == nil || b.blk == nil {
		return nil
	}
	return b.blk
}
