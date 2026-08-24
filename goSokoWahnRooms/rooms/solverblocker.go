package rooms

import "goSokoWahnRooms/soko"

// Filter des Solvers gegen beweisbar nutzlose Aufgaben (M9/M9b: Blocker-
// Muster, M10: regelbasierte Filter): jede neu erzeugte Aufgabe wird nach dem
// Hash-Dedup geprüft - vorwärts gegen Blocker-Muster (brutes CheckAllowed
// inkl. bedingter Kill-Regel) und die Push-Regeln (Freeze/Closed-Diagonal/
// Ziel-Matching), rückwärts gegen die Pull-Regeln (pullDead + Pull-Freeze
// gegen die Startfelder, spielerunabhängig) und optional die Blocker-Muster.
// Alle Beweise sind Aussagen über das LEVEL, nicht über die Raum-Zerlegung -
// sie dürfen deshalb ohne Zusatzbeweis filtern.
//
// Semantik-Kern vorwärts: CheckPush/CheckAllowed verlangen eine NACH-SCHUB-
// Stellung (Pose + zuletzt geschobene Kiste). Die Aufgaben-Stellung ist aber
// eine Nach-LAUF-Stellung (der Spieler ist nach dem letzten Push der Variante
// noch zum Portal gelaufen). Geprüft wird daher die Stellung UNMITTELBAR nach
// dem letzten physischen Push:
//   - die Kisten sind seit dem letzten Push unverändert (Läufe schieben
//     nichts), die Kisten-Bitmaske der Aufgabe ist also auch die der
//     Nach-Schub-Stellung;
//   - Pose und Kisten-Zielfeld liefert ein Replay des Varianten-Laufwegs
//     (einmal je Variante, memoisiert - Eintritts-Feld, OldState und Pfad
//     sind variantengebunden, das Memo gilt die ganze Sitzung);
//   - AUSNAHME Kiste auf dem Eintritts-Feld der Folge-Aufgabe: die Buchung
//     übernimmt erst die nächste Variante, physisch ist die Kiste durch den
//     Austritts-Schritt bereits in Portal-Richtung weitergerückt und der
//     Spieler steht direkt dahinter. Pose ist dann das Eintritts-Feld selbst,
//     die Bitmaske wird entsprechend korrigiert (kein Replay nötig).
// Zwischen-Pushes einer Multi-Push-Variante (nur nach Merges möglich) werden
// nicht einzeln geprüft - bei frischen 1-Feld-Netzen ist jede Variante
// höchstens ein Push und die Prüfdichte damit brute-äquivalent; entgehende
// Zwischen-Deadlocks kosten nie Korrektheit, nur Filterleistung (raumlokale
// Deadlocks dünnt ohnehin der Deadlock-Scan der Merges aus).
//
// Verworfene Aufgaben landen NICHT im Hash (Max' Entscheidung: Hash-Einträge
// sind endlich im Speicher, Wiederholungs-Checks lassen sich wegskalieren;
// Benchmark-Idee "tote Einträge doch merken" bleibt notiert).

// Vergleichs-Schalter für Messungen (Max testet Level-Sätze einmal ohne und
// einmal mit Blocker); langfristig bleiben die Filter dauerhaft aktiv und
// die Schalter entfallen.
const UseBlocker = true

// eigener Schalter für den Rückwärts-Blocker: Max' Messung (2026-08-24,
// Level-Satz mit 5-Steiner-Caches) fand rückwärts fast nichts (ein Level mit
// 49 gegen 2,28M vorwärts) - strukturell erwartbar, denn Pulls erzeugen nur
// lösbare Stellungen und echte Deadlock-Muster können dort nie matchen, nur
// Hinterland-Artefakte durch das doppelte UND der Kill-Regel plus
// Hypothesen-Existenz. Der Check kostet dafür je Rückwärts-Aufgabe mindestens
// einen Trie-Lookup. Das rückwärts-native Werkzeug sind die Pull-Regeln (M10).
const UseBlockerBackward = true

// regelbasierte Filter (M10, brutes soko.Rules): vorwärts CheckPush an der
// Nach-Schub-Stellung, rückwärts CheckPull je beim Zurückrollen neu belegter
// Kistenposition. Unabhängig vom Blocker nutzbar (NewRules braucht nur das
// Feld); die Treffer zählen in dieselben Statistik-Zähler wie der Blocker.
const UseRules = true

// Pose-Memo-Kodierung: 0 = unberechnet, 1 = Variante hat keinen physischen
// Push im Raum (Guard, sollte bei Pushes > 0 nicht vorkommen), sonst
// (Pose+2)<<32 | Zielfeld der zuletzt geschobenen Kiste.
const (
	poseUnknown = uint64(0)
	poseNone    = uint64(1)
)

// baut die Kisten-Bitmaske der Basis-Aufgabe neu auf (einmal je verarbeiteter
// Aufgabe, die Kandidaten schreiben sie per Delta fort)
func (s *Solver) rebuildBaseBoxBits(states []uint64) {
	clear(s.baseBoxBits)
	for i, room := range s.rooms {
		for _, b := range room.States.Get(states[i]) {
			s.baseBoxBits[b>>6] |= 1 << (b & 63)
		}
	}
}

// Kisten-Bitmaske eines Aufgaben-Kandidaten: Basis-Maske plus die
// Zustandsänderungen (nur die letzte Änderung je Raum zählt, wie beim
// Hash-Delta in emitPush/emitPull)
func (s *Solver) candidateBoxBits(states []uint64, changes []stateChange) []uint64 {
	bits := append(s.boxBitsBuf[:0], s.baseBoxBits...)
	s.boxBitsBuf = bits
	for j := range changes {
		idx := changes[j].idx
		stale := false
		for k := j + 1; k < len(changes); k++ {
			if changes[k].idx == idx {
				stale = true
				break
			}
		}
		if stale || states[idx] == changes[j].state {
			continue
		}
		for _, b := range s.rooms[idx].States.Get(states[idx]) {
			bits[b>>6] &^= 1 << (b & 63)
		}
		for _, b := range s.rooms[idx].States.Get(changes[j].state) {
			bits[b>>6] |= 1 << (b & 63)
		}
	}
	return bits
}

// Spielerposition und Kisten-Zielfeld unmittelbar nach dem letzten physischen
// Push einer Variante (Replay des Laufwegs mit den Raum-Kisten von OldState;
// einmal je Variante, memoisiert). entry ist das Eintritts-Feld der Variante,
// inDir die Ankunfts-Richtung (nur relevant, wenn OldState eine Kiste auf
// entry bucht - der Ankunfts-Schritt hat sie physisch bereits in seine
// Richtung geschoben). ok == false: kein physischer Push gefunden (Guard) -
// dann wird nicht gefiltert.
func (s *Solver) lastPushPose(room *Room, vid uint64, entry soko.Wpos, inDir byte) (pose, box soko.Wpos, ok bool) {
	memo := s.poseMemo[room.Index]
	if m := memo[vid]; m != poseUnknown {
		if m == poseNone {
			return 0, 0, false
		}
		return soko.Wpos(m>>32) - 2, soko.Wpos(m & 0xffffffff), true
	}

	v := room.Variants.Get(vid)
	f := s.n.Field
	boxes := append(s.poseBoxBuf[:0], room.States.Get(v.OldState)...)
	defer func() { s.poseBoxBuf = boxes[:0] }()

	// Ankunfts-Push: Kiste lag auf dem Eintritts-Feld (Buchung bei dieser
	// Variante, der Zug gehörte zur Vor-Variante)
	found := false
	for i, b := range boxes {
		if b == entry {
			boxes[i] = f.Neighbor(entry, inDir)
			pose, box, found = entry, boxes[i], true
			break
		}
	}

	// Laufweg ablaufen (beginnt AUF dem Eintritts-Feld, ohne den
	// Eintritts-Schritt). Der letzte Zug ist der Austritts-Schritt: schiebt
	// er eine zuvor rausgeschobene eigene Kiste weiter, gehört dieser Push
	// zur Folge-Variante - dieser Fall (Kiste auf dem Eintritts-Feld der
	// Folge-Aufgabe) wird in den Filter-Funktionen ohne Replay behandelt,
	// das Memo dieser Variante wird dann nie abgefragt.
	pos := entry
	lurd := room.Paths.LURD(v.Path)
	for k := 0; k < len(lurd); k++ {
		d := lurd[k]
		next := f.Neighbor(pos, d)
		for i, b := range boxes {
			if b == next {
				boxes[i] = f.Neighbor(next, d)
				pose, box, found = next, boxes[i], true
				break
			}
		}
		pos = next
	}

	if !found {
		memo[vid] = poseNone
		return 0, 0, false
	}
	memo[vid] = (uint64(pose)+2)<<32 | uint64(box)
	return pose, box, true
}

// prüft einen Vorwärts-Kandidaten (Push-Variante v des Glieds st, Austritt
// über op) gegen Blocker-Muster und Push-Regeln; false = beweisbar tote
// Stellung. boxOnEntry sagt, ob im Zustand der Folge-Aufgabe eine Kiste auf
// op.To liegt (in emitPush bereits für die Portal-Kanonisierung ermittelt).
// Reihenfolge wie brutes pushAllowed: erst der Blocker (Set-Trie-Test ist
// billiger als der Freeze-Fixpunkt), dann die Regeln.
func (s *Solver) checkFilterForward(states []uint64, changes []stateChange,
	list []chainStep, i int32, op *Portal, boxOnEntry bool) bool {
	st := &list[i]
	bits := s.candidateBoxBits(states, changes)

	var pose, box soko.Wpos
	if boxOnEntry {
		// physisch ist die Kiste bereits in Portal-Richtung weitergerückt,
		// der Spieler steht direkt dahinter - perfekte Nach-Schub-Stellung
		dest := s.n.Field.Neighbor(op.To, op.Dir)
		if dest >= s.n.Field.WalkEof() || bits[dest>>6]&(1<<(dest&63)) != 0 {
			return true // defensiv: unerwartete Belegung, nicht filtern
		}
		bits[op.To>>6] &^= 1 << (op.To & 63)
		bits[dest>>6] |= 1 << (dest & 63)
		pose, box = op.To, dest
	} else {
		// Eintritts-Feld und Ankunfts-Richtung der Variante aus dem Ketten-Kontext
		entry, inDir := s.baseEntry, s.baseEntryDir
		if st.parent >= 0 {
			p := &list[st.parent]
			pop := p.room.Outgoing[p.room.Variants.Get(p.variant).PlayerPortal]
			entry, inDir = pop.To, pop.Dir
		}
		var ok bool
		pose, box, ok = s.lastPushPose(st.room, st.variant, entry, inDir)
		if !ok {
			return true
		}
	}

	if s.blk != nil && !s.blk.CheckAllowed(pose, bits) {
		return false
	}
	return s.rules == nil || s.rules.CheckPush(pose, box, bits)
}

// prüft eine RÜCKWÄRTS-Aufgabe gegen Pull-Regeln und Blocker-Muster;
// false = die Vorwärtssuche kann diese Aufgabe nie eintragen, die
// Rückwärtsfront darf sie streichen.
//
// Pull-Regeln (M10, spielerunabhängig): jede beim Zurückrollen neu belegte
// Kistenposition ist eine Pull-Hypothese - CheckPull (pullDead + Pull-Freeze
// gegen die Startfelder) beweist "vorwärts unerreichbar" direkt auf der
// Aufgaben-Maske. Verlustfrei trotz Prüfung nur an der Aufgaben-Grenze:
// ein Pull-Cluster friert nur durch den Zug einer Kiste ein, die selbst mit
// einfriert - jeder seit der (induktiv geprüften) Basis-Aufgabe entstandene
// Cluster enthält also eine der geprüften neuen Positionen.
//
// Blocker (M9b): die Rückwärtsseite kennt den konkreten Vorwärts-Erzeuger
// nicht, wohl aber die Hypothesen-Menge des Viability-Checks in emitPull
// (zustandskonkrete Vorgänger-Pushes über die Gruppen-Portale, eine OBERMENGE
// der echten Erzeuger - inkonsistente Hypothesen können den Check nur
// konservativ überleben lassen, nie fälschlich streichen). Gestrichen wird
// erst, wenn JEDE Hypothese w an ihrer Nach-Schub-Stellung (lastPushPose(w),
// Aufgaben-Maske) verworfen wird; der häufige Fall "kein Muster trifft"
// endet nach EINEM Trie-Check. Startvarianten als Erzeuger sind wie beim
// Viability-Check bewusst außen vor (die Vorwärts-Saat zählt sie vollständig
// auf, das Fronten-Treffen passiert dann eine Push-Grenze später).
//
// AUSNAHME Kiste auf dem Eintritts-Feld (kantenspezifische Aufgabe): wie
// vorwärts exakt prüfbar - physisch ist die Kiste in Portal-Richtung
// weitergerückt, Pose = Eintritts-Feld, Maske korrigiert.
func (s *Solver) checkFilterBackward(states []uint64, changes []stateChange, room *Room, portalIdx uint32) bool {
	cur := func(idx uint32) uint64 {
		for j := len(changes) - 1; j >= 0; j-- {
			if changes[j].idx == idx {
				return changes[j].state
			}
		}
		return states[idx]
	}
	ip := room.Incoming[portalIdx]
	bits := s.candidateBoxBits(states, changes)

	boxOnEntry := stateHasBox(room, cur(room.Index), ip.To)
	var dest soko.Wpos
	if boxOnEntry {
		dest = s.n.Field.Neighbor(ip.To, ip.Dir)
		if dest >= s.n.Field.WalkEof() || bits[dest>>6]&(1<<(dest&63)) != 0 {
			return true // defensiv: unerwartete Belegung, nicht filtern
		}
		bits[ip.To>>6] &^= 1 << (ip.To & 63)
		bits[dest>>6] |= 1 << (dest & 63)
	}

	// --- Pull-Regeln: neu belegte Positionen je effektiv geändertem Raum ---
	if s.rules != nil {
		for j := range changes {
			idx := changes[j].idx
			stale := false
			for k := j + 1; k < len(changes); k++ {
				if changes[k].idx == idx {
					stale = true
					break
				}
			}
			if stale || states[idx] == changes[j].state {
				continue
			}
			oldBoxes := s.rooms[idx].States.Get(states[idx])
			o := 0
			for _, p := range s.rooms[idx].States.Get(changes[j].state) {
				for o < len(oldBoxes) && oldBoxes[o] < p {
					o++
				}
				if o < len(oldBoxes) && oldBoxes[o] == p {
					o++
					continue // Kiste stand schon da (in der Vorgänger-Aufgabe geprüft)
				}
				if boxOnEntry && p == ip.To {
					p = dest // physische Position der gebuchten Eintritts-Feld-Kiste
				}
				if !s.rules.CheckPull(p, bits) {
					return false
				}
			}
		}
	}

	if s.blk == nil || !UseBlockerBackward {
		return true
	}

	if boxOnEntry {
		return s.blk.CheckAllowed(ip.To, bits)
	}

	// kanonische Aufgabe: existenzieller Check über alle Vorgänger-Hypothesen
	hypotheses := 0
	for _, pIdx := range s.portalGroup[room.Index][portalIdx] {
		gip := room.Incoming[pIdx]
		from := gip.FromRoom
		for _, wid := range s.rev[from.Index].byExitPush[gip.Opposite.Index][cur(from.Index)] {
			hypotheses++
			entryPortal := s.rev[from.Index].entryPortal[wid]
			if entryPortal == NoPortal {
				return true // Guard: sollte nicht vorkommen (byExitPush ohne Startvarianten)
			}
			eip := from.Incoming[entryPortal]
			pose, _, ok := s.lastPushPose(from, wid, eip.To, eip.Dir)
			if !ok {
				return true // Guard: kein physischer Push gefunden - nicht filtern
			}
			if s.blk.CheckAllowed(pose, bits) {
				return true // ein möglicher Erzeuger überlebt
			}
		}
	}
	return hypotheses == 0 // defensiv: ohne Hypothesen (sollte der Viability-Check verhindern) nicht filtern
}
