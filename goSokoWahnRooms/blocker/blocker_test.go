package blocker

import (
	"path/filepath"
	"testing"

	"goSokoWahnRooms/maps"
	"goSokoWahnRooms/soko"
)

// Bewusste Abweichung von brute: die Tests mit brutes Suchmaschine
// (TestBlockerKeepsOptimalSolution und die Lösungs-Regressionen in den
// Stufen-Tests) sind nicht mitkopiert - sie bleiben in brute verankert,
// das Rooms-Pendant ist der Solver-Anker mit Blocker in rooms/solver_test.go.

// kleines Mehrkisten-Level (Referenz: 16 Züge optimal)
const mapSmall = `
#######
#.@ # #
#$* $ #
#   $ #
# ..  #
#  *  #
#######
`

// berechnet alle Blocker-Stufen eines Feldes
func buildBlocker(t *testing.T, field *soko.Field, cachePath string) *Blocker {
	t.Helper()
	b := New(field, cachePath)
	for b.Next(1000000000) {
	}
	if b.Creating() {
		t.Fatal("Blocker-Erstellung wurde nicht abgeschlossen")
	}
	return b
}

// Cache: nach dem Speichern muss ein zweiter Blocker alle Stufen laden und sofort fertig sein
func TestBlockerCacheResume(t *testing.T) {
	field, err := soko.Parse(mapSmall)
	if err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(t.TempDir(), CacheName(field))

	first := buildBlocker(t, field, cachePath)
	firstStats := first.GetStats()
	if len(firstStats.Stages) == 0 {
		t.Fatal("keine Blocker-Stufen berechnet")
	}

	// zweiter Blocker lädt den Cache und muss ohne Rechnen sofort abschließen
	second := New(field, cachePath)
	steps := 0
	for second.Next(1000000000) {
		steps++
	}
	if steps != 0 {
		t.Errorf("Cache-Wiederaufnahme hat %d Rechenschritte gebraucht (erwartet: 0)", steps)
	}

	secondStats := second.GetStats()
	if len(secondStats.Stages) != len(firstStats.Stages) {
		t.Fatalf("Stufenanzahl weicht ab: %d statt %d", len(secondStats.Stages), len(firstStats.Stages))
	}
	for i := range firstStats.Stages {
		if firstStats.Stages[i] != secondStats.Stages[i] {
			t.Errorf("Stufe %d weicht ab: %+v statt %+v", i+1, secondStats.Stages[i], firstStats.Stages[i])
		}
	}
}

// Cache: Abbruch nach zwei Stufen, Wiederaufnahme muss bei Stufe 3 weitermachen
// und am Ende dieselben Stufen liefern wie ein kompletter Durchlauf
func TestBlockerCachePartialResume(t *testing.T) {
	field, err := soko.Parse(mapSmall)
	if err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(t.TempDir(), CacheName(field))

	// nur die ersten beiden Stufen berechnen, dann abbrechen
	partial := New(field, cachePath)
	for len(partial.GetStats().Stages) < 2 && partial.Next(1000000000) {
	}
	partial.Abort()

	// Wiederaufnahme: lädt zwei Stufen aus dem Cache und rechnet den Rest
	resumed := buildBlocker(t, field, cachePath)

	// Vergleich gegen einen kompletten Durchlauf ohne Cache
	full := buildBlocker(t, field, "")

	resumedStats, fullStats := resumed.GetStats(), full.GetStats()
	if len(resumedStats.Stages) != len(fullStats.Stages) {
		t.Fatalf("Stufenanzahl weicht ab: %d statt %d", len(resumedStats.Stages), len(fullStats.Stages))
	}
	for i := range fullStats.Stages {
		if resumedStats.Stages[i] != fullStats.Stages[i] {
			t.Errorf("Stufe %d weicht ab: %+v statt %+v", i+1, resumedStats.Stages[i], fullStats.Stages[i])
		}
	}
}

// fester Anker der Vanilla-Blocker-Stufen (Bx-Semantik mit bedingter Kill-Regel;
// Herkunft der Werte in docs/history.md). Vanilla bleibt mit allen Stufen unter
// der Muster-Schwelle (RulesPatternThreshold) und baut deshalb komplett
// klassisch - die adaptive Regel-Filterung des Stufenbaus greift nur bei
// Muster-Explosions-Levels.
func TestBlockerVanillaStages(t *testing.T) {
	if testing.Short() {
		t.Skip("Vanilla-Blocker dauert ca. 1 Sekunde plus Lösungszeit (übersprungen mit -short)")
	}

	field, err := soko.Parse(maps.MapVanilla)
	if err != nil {
		t.Fatal(err)
	}

	b := buildBlocker(t, field, "")
	expected := []StageStats{
		{BoxCount: 1, PatternCount: 17, CheckedStates: 92},
		{BoxCount: 2, PatternCount: 218, CheckedStates: 2257},
		{BoxCount: 3, PatternCount: 496, CheckedStates: 27219},
		{BoxCount: 4, PatternCount: 1173, CheckedStates: 210093},
		{BoxCount: 5, PatternCount: 2652, CheckedStates: 1071408},
	}

	stats := b.GetStats()
	if len(stats.Stages) != len(expected) {
		t.Fatalf("erwartet %d Stufen, erhalten: %d", len(expected), len(stats.Stages))
	}
	for i, want := range expected {
		if stats.Stages[i] != want {
			t.Errorf("Stufe %d: erwartet %+v, erhalten %+v", i+1, want, stats.Stages[i])
		}
	}
}

// Level 201 von game-sokoban.com (8 Kisten): hier zeigte sich der Unterschied
// zwischen SokowahnBlocker (plain) und SokowahnBlockerBx zuerst
const mapLid201 = `
  ###########
 ##         ##
 #  $     $  #
 # $# #.# #$ #
 #    #*#    #####
 #  ###.###  #   #
 #  .*.@.*.      #
 #  ###.###  #   #
 #    #*#    #####
 # $# #.# #$ #
 #  $     $  #
 ##         ##
  ###########
`

// fester Anker der ersten drei Blocker-Stufen von Level 201: sie bleiben unter der
// Muster-Schwelle (RulesPatternThreshold) und bauen klassisch (Herkunft der Werte
// in docs/history.md).
func TestBlockerLid201Stages(t *testing.T) {
	if testing.Short() {
		t.Skip("Level-201-Blocker dauert ein paar Sekunden (übersprungen mit -short)")
	}

	field, err := soko.Parse(mapLid201)
	if err != nil {
		t.Fatal(err)
	}

	// nur bis Stufe 3 rechnen (die höheren Stufen wären deutlich teurer)
	b := New(field, "")
	for b.Next(1000000000) {
		if len(b.GetStats().Stages) >= 3 {
			b.Abort()
			break
		}
	}

	expected := []StageStats{
		{BoxCount: 1, PatternCount: 80, CheckedStates: 214},
		{BoxCount: 2, PatternCount: 2288, CheckedStates: 10272},
		{BoxCount: 3, PatternCount: 1819, CheckedStates: 233120},
	}

	stats := b.GetStats()
	if len(stats.Stages) != len(expected) {
		t.Fatalf("erwartet %d Stufen, erhalten: %d", len(expected), len(stats.Stages))
	}
	for i, want := range expected {
		if stats.Stages[i] != want {
			t.Errorf("Stufe %d: erwartet %+v, erhalten %+v", i+1, want, stats.Stages[i])
		}
	}
}
