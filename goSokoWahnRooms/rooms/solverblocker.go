package rooms

import "goSokoWahnRooms/soko"

// Blocker-Filter der Vorwärtssuche (Milestone 1, nur vorwärts): jede neu
// erzeugte Aufgabe wird nach dem Hash-Dedup gegen die Blocker-Muster des
// Levels geprüft (brutes CheckAllowed inkl. bedingter Kill-Regel). Die Muster
// sind Aussagen über das LEVEL, nicht über die Raum-Zerlegung - sie dürfen
// deshalb ohne Zusatzbeweis filtern.
//
// Semantik-Kern: CheckAllowed setzt eine NACH-SCHUB-Stellung voraus (die
// bedingte Kill-Regel argumentiert über die zuletzt geschobene Kiste). Die
// Aufgaben-Stellung ist aber eine Nach-LAUF-Stellung (der Spieler ist nach dem
// letzten Push der Variante noch zum Portal gelaufen). Geprüft wird daher die
// Stellung UNMITTELBAR nach dem letzten physischen Push:
//   - die Kisten sind seit dem letzten Push unverändert (Läufe schieben
//     nichts), die Kisten-Bitmaske der Aufgabe ist also auch die der
//     Nach-Schub-Stellung;
//   - die Spielerposition liefert ein Replay des Varianten-Laufwegs (einmal
//     je Variante, memoisiert - Eintritts-Feld, OldState und Pfad sind
//     variantengebunden, das Memo gilt die ganze Sitzung);
//   - AUSNAHME Kiste auf dem Eintritts-Feld der Folge-Aufgabe: die Buchung
//     übernimmt erst die nächste Variante, physisch ist die Kiste durch den
//     Austritts-Schritt bereits in Portal-Richtung weitergerückt und der
//     Spieler steht direkt dahinter. Pose ist dann das Eintritts-Feld selbst,
//     die Bitmaske wird entsprechend korrigiert (kein Replay nötig).
//
// Verworfene Aufgaben landen NICHT im Hash (Max' Entscheidung: Hash-Einträge
// sind endlich im Speicher, Wiederholungs-Checks lassen sich wegskalieren;
// Benchmark-Idee "tote Einträge doch merken" bleibt notiert).

// Vergleichs-Schalter für Messungen (Max testet Level-Sätze einmal ohne und
// einmal mit Blocker); langfristig bleibt der Blocker dauerhaft aktiv und
// der Schalter entfällt.
const UseBlocker = true

// Pose-Memo-Kodierung: 0 = unberechnet, 1 = Variante hat keinen physischen
// Push im Raum (Guard, sollte bei Pushes > 0 nicht vorkommen), sonst Pose+2.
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
// Hash-Delta in emitPush)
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

// Spielerposition unmittelbar nach dem letzten physischen Push einer Variante
// (Replay des Laufwegs mit den Raum-Kisten von OldState; einmal je Variante,
// memoisiert). entry ist das Eintritts-Feld der Variante, inDir die
// Ankunfts-Richtung (nur relevant, wenn OldState eine Kiste auf entry bucht -
// der Ankunfts-Schritt hat sie physisch bereits in seine Richtung geschoben).
// ok == false: kein physischer Push gefunden (Guard) - dann wird nicht gefiltert.
func (s *Solver) lastPushPose(room *Room, vid uint64, entry soko.Wpos, inDir byte) (pose soko.Wpos, ok bool) {
	memo := s.poseMemo[room.Index]
	if m := memo[vid]; m != poseUnknown {
		if m == poseNone {
			return 0, false
		}
		return soko.Wpos(m - 2), true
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
			pose, found = entry, true
			break
		}
	}

	// Laufweg ablaufen (beginnt AUF dem Eintritts-Feld, ohne den
	// Eintritts-Schritt). Der letzte Zug ist der Austritts-Schritt: schiebt
	// er eine zuvor rausgeschobene eigene Kiste weiter, gehört dieser Push
	// zur Folge-Variante - dieser Fall (Kiste auf dem Eintritts-Feld der
	// Folge-Aufgabe) wird in checkBlockerForward ohne Replay behandelt,
	// das Memo dieser Variante wird dann nie abgefragt.
	pos := entry
	lurd := room.Paths.LURD(v.Path)
	for k := 0; k < len(lurd); k++ {
		d := lurd[k]
		next := f.Neighbor(pos, d)
		for i, b := range boxes {
			if b == next {
				boxes[i] = f.Neighbor(next, d)
				pose, found = next, true
				break
			}
		}
		pos = next
	}

	if !found {
		memo[vid] = poseNone
		return 0, false
	}
	memo[vid] = uint64(pose) + 2
	return pose, true
}

// prüft einen Aufgaben-Kandidaten (Push-Variante v des Glieds st, Austritt
// über op) gegen die Blocker-Muster; false = beweisbar tote Stellung.
// boxOnEntry sagt, ob im Zustand der Folge-Aufgabe eine Kiste auf op.To liegt
// (in emitPush bereits für die Portal-Kanonisierung ermittelt).
func (s *Solver) checkBlockerForward(states []uint64, changes []stateChange,
	list []chainStep, i int32, op *Portal, boxOnEntry bool) bool {
	st := &list[i]
	bits := s.candidateBoxBits(states, changes)

	if boxOnEntry {
		// physisch ist die Kiste bereits in Portal-Richtung weitergerückt,
		// der Spieler steht direkt dahinter - perfekte Nach-Schub-Stellung
		dest := s.n.Field.Neighbor(op.To, op.Dir)
		if dest >= s.n.Field.WalkEof() || bits[dest>>6]&(1<<(dest&63)) != 0 {
			return true // defensiv: unerwartete Belegung, nicht filtern
		}
		bits[op.To>>6] &^= 1 << (op.To & 63)
		bits[dest>>6] |= 1 << (dest & 63)
		return s.blk.CheckAllowed(op.To, bits)
	}

	// Eintritts-Feld und Ankunfts-Richtung der Variante aus dem Ketten-Kontext
	entry, inDir := s.baseEntry, s.baseEntryDir
	if st.parent >= 0 {
		p := &list[st.parent]
		pop := p.room.Outgoing[p.room.Variants.Get(p.variant).PlayerPortal]
		entry, inDir = pop.To, pop.Dir
	}
	pose, ok := s.lastPushPose(st.room, st.variant, entry, inDir)
	if !ok {
		return true
	}
	return s.blk.CheckAllowed(pose, bits)
}
