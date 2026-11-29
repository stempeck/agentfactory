package telemetry

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type packageSource struct {
	files map[string]*ast.File
}

func parsePackageSource(t *testing.T) packageSource {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("listing package sources: %v", err)
	}
	src := packageSource{files: map[string]*ast.File{}}
	fset := token.NewFileSet()
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		src.files[name] = f
	}
	return src
}

func (p packageSource) valueSpec(tok token.Token, name string) *ast.ValueSpec {
	for _, f := range p.files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != tok {
				continue
			}
			for _, s := range gd.Specs {
				vs := s.(*ast.ValueSpec)
				for _, n := range vs.Names {
					if n.Name == name {
						return vs
					}
				}
			}
		}
	}
	return nil
}

// initialiser returns the expression a package var or const is declared with.
func (p packageSource) initialiser(tok token.Token, name string) ast.Expr {
	vs := p.valueSpec(tok, name)
	if vs == nil {
		return nil
	}
	for i, n := range vs.Names {
		if n.Name == name && i < len(vs.Values) {
			return vs.Values[i]
		}
	}
	return nil
}

// funcsNaming lists the functions whose bodies use the identifier.
func (p packageSource) funcsNaming(ident string) []string {
	var out []string
	for _, f := range p.files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == ident {
					out = append(out, fd.Name.Name)
					return false
				}
				return true
			})
		}
	}
	return out
}

// TestRetentionShippedValues pins the operator's numbers (D-23) and that the code reads them
// through the vars the tests lower, initialised from the constants, never from a second literal
// that can drift. It fails against a 390-day duration for the age and against a var initialised
// from its own literal.
func TestRetentionShippedValues(t *testing.T) {
	if recordRetentionMonths != 13 {
		t.Errorf("recordRetentionMonths = %d, want 13", recordRetentionMonths)
	}
	var months any = recordRetentionMonths
	if reflect.TypeOf(months) == reflect.TypeOf(time.Duration(0)) || reflect.TypeOf(months).Kind() != reflect.Int {
		t.Errorf("recordRetentionMonths is a %T; it is a count of calendar months, not a duration", months)
	}
	if recordRetentionGuardBytes != 250<<20 {
		t.Errorf("recordRetentionGuardBytes = %d, want %d (250 MiB)", recordRetentionGuardBytes, 250<<20)
	}
	if rotateAtBytes != 10<<20 {
		t.Errorf("rotateAtBytes = %d at test start, want %d (10 MiB)", rotateAtBytes, 10<<20)
	}
	if retentionGuardBytes != recordRetentionGuardBytes {
		t.Errorf("retentionGuardBytes = %d at test start, want recordRetentionGuardBytes", retentionGuardBytes)
	}

	src := parsePackageSource(t)
	for _, v := range []struct{ name, wantConst string }{
		{"retentionGuardBytes", "recordRetentionGuardBytes"},
		{"rotateAtBytes", ""},
	} {
		init := src.initialiser(token.VAR, v.name)
		id, ok := init.(*ast.Ident)
		if !ok {
			t.Errorf("var %s is initialised from %T, want the identifier of its shipped constant", v.name, init)
			continue
		}
		if v.wantConst != "" && id.Name != v.wantConst {
			t.Errorf("var %s is initialised from %s, want %s", v.name, id.Name, v.wantConst)
		}
		if src.valueSpec(token.CONST, id.Name) == nil {
			t.Errorf("var %s is initialised from %s, which is not a package constant", v.name, id.Name)
			continue
		}
		if fns := src.funcsNaming(id.Name); len(fns) > 0 {
			t.Errorf("constant %s is read directly by %v; the code must read var %s so the lowered value reaches it",
				id.Name, fns, v.name)
		}
	}
}

// TestRetentionCutoffCalendarMonths pins RL-70's cutoff: the same day and clock time 13 calendar
// months back, clamped to the last day of a shorter month, in UTC. time.AddDate normalises
// 2026-11-31 to 2026-12-01 and so deletes records younger than 13 months; a 390-day or 13×30-day
// duration drifts off the calendar.
func TestRetentionCutoffCalendarMonths(t *testing.T) {
	cases := []struct{ now, want string }{
		{"2027-12-31T10:20:30.123Z", "2026-11-30T10:20:30.123Z"},
		{"2027-03-15T10:20:30.123Z", "2026-02-15T10:20:30.123Z"},
		{"2029-03-31T00:00:00.000Z", "2028-02-29T00:00:00.000Z"},
		{"2028-03-31T23:59:59.999Z", "2027-02-28T23:59:59.999Z"},
		{"2027-01-31T08:00:00.000Z", "2025-12-31T08:00:00.000Z"},
		{"2027-05-31T12:00:00.000Z", "2026-04-30T12:00:00.000Z"},
		{"2027-07-01T00:00:00.000Z", "2026-06-01T00:00:00.000Z"},
		// The calendar is UTC's. Local-calendar arithmetic gives 2026-11-29T20:00Z here.
		{"2027-12-31T01:00:00.000+05:00", "2026-11-30T20:00:00.000Z"},
	}
	for _, c := range cases {
		got := retentionCutoff(mustParse(t, c.now), recordRetentionMonths)
		if want := mustParse(t, c.want); !got.Equal(want) {
			t.Errorf("cutoff at %s = %s, want %s", c.now, got.UTC().Format(time.RFC3339Nano), c.want)
		}
	}
}

// TestRetentionKeepsThirteenMonths drives the age rule through a real rotation. The clock is set
// in 2030 while the files carry 2026 modification times, so a rule keyed on mtime deletes
// everything; the mixed generations catch a rule keyed on the last line or the oldest record.
func TestRetentionKeepsThirteenMonths(t *testing.T) {
	now := time.Date(2030, 6, 15, 12, 0, 0, 0, time.UTC)
	const (
		aged14       = "2029-04-15T12:00:00.000Z"
		cutoffLess1  = "2029-05-15T11:59:59.999Z"
		atCutoff     = "2029-05-15T12:00:00.000Z"
		recent       = "2030-06-14T12:00:00.000Z"
		twelveMonths = "2029-06-15T12:00:00.000Z"
	)

	t.Run("generations whose newest record is before the cutoff go, every other stays whole", func(t *testing.T) {
		dir := mkStore(t)
		writeRecords(t, genFile(dir, "steps", "a", "000001"), stepAt("a", "aged-14mo", aged14))
		writeRecords(t, genFile(dir, "steps", "a", "000002"), stepAt("a", "aged-cutoff-1ms", cutoffLess1))
		writeRecords(t, genFile(dir, "steps", "a", "000003"), stepAt("a", "kept-at-cutoff", atCutoff))
		writeRecords(t, genFile(dir, "steps", "a", "000004"),
			stepAt("a", "kept-recent-first", recent), stepAt("a", "kept-old-last", "2029-03-01T00:00:00.000Z"))
		writeRecords(t, genFile(dir, "steps", "a", "000005"),
			stepAt("a", "kept-old-first", "2029-02-01T00:00:00.000Z"), stepAt("a", "kept-recent-last", twelveMonths))

		shrinkCaps(t, 1)
		setRetentionNow(t, now)
		if err := AppendEvent(dir, stepAt("a", "trigger", "2030-06-15T11:00:00.000Z")); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}

		got, stats := readAll(t, dir, "a")
		want := []string{"kept-at-cutoff", "kept-recent-first", "kept-old-last", "kept-old-first", "kept-recent-last", "trigger"}
		if g := stepIDs(got); !reflect.DeepEqual(g, want) {
			t.Errorf("readable after the age rule = %v, want %v", g, want)
		}
		for _, seq := range []string{"000001", "000002"} {
			if !absent(genFile(dir, "steps", "a", seq)) {
				t.Errorf("g%s holds only records before the cutoff and survived", seq)
			}
		}
		for _, seq := range []string{"000003", "000004", "000005", "000006"} {
			if absent(genFile(dir, "steps", "a", seq)) {
				t.Errorf("g%s is missing; it holds a record at or after the cutoff", seq)
			}
		}
		if stats.Dropped != 0 || stats.DroppedUnexported != 0 {
			t.Errorf("stats = %+v: an age deletion is retention, not loss", stats)
		}

		rec := readRetention(t, dir, "a")
		s := rec.Steps
		if s.DeletedByAgeRecords != 2 || s.DeletedByAgeGenerations != 2 {
			t.Errorf("steps age deletions = %d records / %d generations, want 2 / 2", s.DeletedByAgeRecords, s.DeletedByAgeGenerations)
		}
		if s.DeletedUnexportedRecords != 2 {
			t.Errorf("steps unexported among deletions = %d, want 2 (the cursor never advanced)", s.DeletedUnexportedRecords)
		}
		if !sameInstant(t, s.DeletedThroughTS, cutoffLess1) {
			t.Errorf("steps deleted_through_ts = %q, want %s (the newest ts any deleted generation held)", s.DeletedThroughTS, cutoffLess1)
		}
		if s.DeletedByGuardRecords != 0 || s.DeletedByGuardGenerations != 0 || s.GuardHits != 0 {
			t.Errorf("steps guard counts = %+v, want none: nothing is near the guard", s)
		}
		if rec.Cost != (retentionCounts{}) {
			t.Errorf("cost counts = %+v, want zero: no cost generation exists", rec.Cost)
		}
	})

	t.Run("one rotation of the cost file trims the step file too and never its live file", func(t *testing.T) {
		dir := mkStore(t)
		writeRecords(t, genFile(dir, "steps", "a", "000001"), stepAt("a", "aged-step", aged14))
		stepLive := stepAt("a", "aged-live", "2029-04-15T13:00:00.000Z")
		writeRecords(t, liveFile(dir, "steps", "a"), stepLive)
		liveBefore := fileBytes(t, liveFile(dir, "steps", "a"))

		var costs []StepEvent
		for i, ts := range []string{"2030-06-15T09:00:00.000Z", "2030-06-15T09:30:00.000Z", "2030-06-15T10:00:00.000Z"} {
			costs = append(costs, costAt("a", EventCostCell, "settle-"+string(rune('a'+i)), ts))
		}
		// The step live file stays below the threshold, so only the cost file closes.
		shrinkCaps(t, lineSize(t, stepLive)+1)
		setRetentionNow(t, now)
		for _, c := range costs {
			if err := AppendCostEvent(dir, c); err != nil {
				t.Fatalf("AppendCostEvent: %v", err)
			}
		}

		if gens := generations(t, dir, "cost", "a"); len(gens) == 0 {
			t.Fatalf("the cost file never closed a generation; the fixture did not rotate")
		}
		if !absent(genFile(dir, "steps", "a", "000001")) {
			t.Errorf("the 14-month-old step generation survived a rotation of the agent's cost file")
		}
		if b, err := os.ReadFile(liveFile(dir, "steps", "a")); err != nil || string(b) != string(liveBefore) {
			t.Errorf("the step live file changed or vanished (err %v); the live file is never deleted", err)
		}
		got, _, err := ReadCostEvents(dir, Filter{Agent: "a"})
		if err != nil {
			t.Fatalf("ReadCostEvents: %v", err)
		}
		if len(got) != len(costs) {
			t.Errorf("readable cost records = %d, want %d", len(got), len(costs))
		}
		rec := readRetention(t, dir, "a")
		if rec.Steps.DeletedByAgeGenerations != 1 || rec.Steps.DeletedByAgeRecords != 1 {
			t.Errorf("steps age deletions = %+v, want 1 record / 1 generation", rec.Steps)
		}
		if !sameInstant(t, rec.Steps.DeletedThroughTS, aged14) {
			t.Errorf("steps deleted_through_ts = %q, want %s", rec.Steps.DeletedThroughTS, aged14)
		}
		if rec.Cost.DeletedByAgeGenerations != 0 || rec.Cost.DeletedByGuardGenerations != 0 {
			t.Errorf("cost deletions = %+v, want none", rec.Cost)
		}
	})
}

// runWithDeadline fails rather than hangs when the code under test blocks on a lock it already
// holds (RL-61: no path takes the per-agent lock twice).
func runWithDeadline(t *testing.T, what string, fn func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return within 10s: a self-deadlock on the per-agent lock", what)
	}
}

// TestRetentionGuardDeletesOldestAndCounts pins the 250 MiB guard (lowered here): it counts both
// files' closed generations and both live files, deletes the generation whose newest record is
// oldest across both files, never deletes a live file, and books a guarded step generation as loss
// while a cost deletion moves no loss counter.
func TestRetentionGuardDeletesOldestAndCounts(t *testing.T) {
	now := time.Date(2026, 7, 22, 20, 0, 0, 0, time.UTC)

	t.Run("oldest by newest record across both files, until under the guard", func(t *testing.T) {
		dir := mkStore(t)
		s1 := stepAt("a", "s1", "2026-07-22T18:00:02.000Z")
		s2 := stepAt("a", "s2", "2026-07-22T18:00:02.500Z")
		writeRecords(t, genFile(dir, "cost", "a", "000001"), costAt("a", EventCostCell, "c1", "2026-07-22T18:00:01.000Z"))
		writeRecords(t, genFile(dir, "steps", "a", "000001"), s1, s2)
		writeRecords(t, genFile(dir, "cost", "a", "000002"), costAt("a", EventCostCell, "c2", "2026-07-22T18:00:03.000Z"))
		writeRecords(t, genFile(dir, "steps", "a", "000002"),
			stepAt("a", "s3", "2026-07-22T18:00:04.000Z"), stepAt("a", "s4", "2026-07-22T18:00:04.500Z"))
		writeRecords(t, genFile(dir, "steps", "a", "000003"), stepAt("a", "s5", "2026-07-22T18:00:05.000Z"))
		if err := markExported(dir, "a", []StepEvent{s1}); err != nil {
			t.Fatalf("markExported: %v", err)
		}
		trigger := stepAt("a", "s6", "2026-07-22T18:00:06.000Z")

		var total int64
		for _, p := range []string{
			genFile(dir, "cost", "a", "000001"), genFile(dir, "steps", "a", "000001"),
			genFile(dir, "cost", "a", "000002"), genFile(dir, "steps", "a", "000002"),
			genFile(dir, "steps", "a", "000003"),
		} {
			total += fileSize(t, p)
		}
		total += lineSize(t, trigger)
		guard := total - fileSize(t, genFile(dir, "cost", "a", "000001")) - fileSize(t, genFile(dir, "steps", "a", "000001"))

		shrinkCaps(t, 1)
		setRetentionNow(t, now)
		shrinkGuard(t, guard)
		runWithDeadline(t, "AppendEvent", func() error { return AppendEvent(dir, trigger) })

		rel := func(p string) string { r, _ := filepath.Rel(dir, p); return r }
		for _, p := range []string{genFile(dir, "cost", "a", "000001"), genFile(dir, "steps", "a", "000001")} {
			if !absent(p) {
				t.Errorf("%s survived; it is among the two oldest generations by newest record", rel(p))
			}
		}
		for _, p := range []string{
			genFile(dir, "cost", "a", "000002"), genFile(dir, "steps", "a", "000002"), genFile(dir, "steps", "a", "000003"),
		} {
			if absent(p) {
				t.Errorf("%s was deleted; deleting the two oldest already brings the agent under the guard", rel(p))
			}
		}
		if absent(genFile(dir, "steps", "a", "000004")) {
			t.Errorf("steps/a.jsonl.g000004 is missing: the trigger's rotation did not close it, or the guard deleted the newest generation")
		}

		got, stats := readAll(t, dir, "a")
		if g, want := stepIDs(got), []string{"s3", "s4", "s5", "s6"}; !reflect.DeepEqual(g, want) {
			t.Errorf("readable steps = %v, want %v", g, want)
		}
		if stats.Dropped != 2 || stats.DroppedUnexported != 1 {
			t.Errorf("stats = %+v, want Dropped 2 (the guarded step generation) and DroppedUnexported 1 (s2; s1 was exported)", stats)
		}
		costs, _, err := ReadCostEvents(dir, Filter{Agent: "a"})
		if err != nil {
			t.Fatalf("ReadCostEvents: %v", err)
		}
		if g, want := stepIDs(costs), []string{"c2"}; !reflect.DeepEqual(g, want) {
			t.Errorf("readable cost = %v, want %v", g, want)
		}

		rec := readRetention(t, dir, "a")
		wantSteps := retentionCounts{DeletedByGuardRecords: 2, DeletedByGuardGenerations: 1, GuardHits: 1,
			DeletedUnexportedRecords: 1, DeletedThroughTS: rec.Steps.DeletedThroughTS}
		if rec.Steps != wantSteps || !sameInstant(t, rec.Steps.DeletedThroughTS, "2026-07-22T18:00:02.500Z") {
			t.Errorf("steps retention = %+v, want %+v through 2026-07-22T18:00:02.500Z", rec.Steps, wantSteps)
		}
		wantCost := retentionCounts{DeletedByGuardRecords: 1, DeletedByGuardGenerations: 1, GuardHits: 1,
			DeletedThroughTS: rec.Cost.DeletedThroughTS}
		if rec.Cost != wantCost || !sameInstant(t, rec.Cost.DeletedThroughTS, "2026-07-22T18:00:01.000Z") {
			t.Errorf("cost retention = %+v, want %+v through 2026-07-22T18:00:01.000Z", rec.Cost, wantCost)
		}
	})

	t.Run("the live files count toward the guard", func(t *testing.T) {
		dir := mkStore(t)
		writeRecords(t, genFile(dir, "cost", "a", "000001"), costAt("a", EventCostCell, "c1", "2026-07-22T18:00:01.000Z"))
		writeRecords(t, genFile(dir, "steps", "a", "000001"), stepAt("a", "s1", "2026-07-22T18:00:02.000Z"))
		costLive := costAt("a", EventCostCell, "c3", "2026-07-22T18:00:07.000Z")
		writeRecords(t, liveFile(dir, "cost", "a"), costLive)
		costLiveBefore := fileBytes(t, liveFile(dir, "cost", "a"))
		s2 := stepAt("a", "s2", "2026-07-22T18:00:05.000Z")
		writeRecords(t, liveFile(dir, "steps", "a"), s2)
		trigger := stepAt("a", "s3", "2026-07-22T18:00:06.000Z")

		rotateAt := int64(len(costLiveBefore))
		if lineSize(t, s2)+lineSize(t, trigger) <= rotateAt {
			t.Fatalf("fixture premise: the step live file must cross the threshold the cost live file sits at")
		}
		closed := fileSize(t, genFile(dir, "cost", "a", "000001")) + fileSize(t, genFile(dir, "steps", "a", "000001")) +
			lineSize(t, s2) + lineSize(t, trigger)

		shrinkCaps(t, rotateAt)
		setRetentionNow(t, now)
		// Closed generations alone are under the guard; with the cost live file they are one byte over.
		shrinkGuard(t, closed+int64(len(costLiveBefore))-1)
		runWithDeadline(t, "AppendEvent", func() error { return AppendEvent(dir, trigger) })

		if !absent(genFile(dir, "cost", "a", "000001")) {
			t.Errorf("cost g000001 survived: the guard ignored the live files' bytes")
		}
		if absent(genFile(dir, "steps", "a", "000001")) {
			t.Errorf("steps g000001 was deleted; one deletion already brings the agent under the guard")
		}
		if b, err := os.ReadFile(liveFile(dir, "cost", "a")); err != nil || string(b) != string(costLiveBefore) {
			t.Errorf("the cost live file changed or vanished (err %v); the guard never deletes a live file", err)
		}
		if _, stats := readAll(t, dir, "a"); stats.Dropped != 0 || stats.DroppedUnexported != 0 {
			t.Errorf("stats = %+v: a cost deletion moves no loss counter", stats)
		}
		rec := readRetention(t, dir, "a")
		if rec.Cost.DeletedByGuardGenerations != 1 || rec.Cost.DeletedByGuardRecords != 1 || rec.Cost.GuardHits != 1 {
			t.Errorf("cost retention = %+v, want one guarded generation of one record and one guard hit", rec.Cost)
		}
		if rec.Steps.DeletedByGuardGenerations != 0 {
			t.Errorf("steps retention = %+v, want no step deletion", rec.Steps)
		}
	})

	t.Run("live files alone over the guard: every closed generation goes, the live files stay", func(t *testing.T) {
		dir := mkStore(t)
		writeRecords(t, genFile(dir, "cost", "a", "000001"), costAt("a", EventCostCell, "c1", "2026-07-22T18:00:01.000Z"))
		writeRecords(t, genFile(dir, "steps", "a", "000001"), stepAt("a", "s1", "2026-07-22T18:00:02.000Z"))
		writeRecords(t, liveFile(dir, "cost", "a"), costAt("a", EventCostCell, "c3", "2026-07-22T18:00:07.000Z"))
		costLiveBefore := fileBytes(t, liveFile(dir, "cost", "a"))
		trigger := stepAt("a", "s2", "2026-07-22T18:00:05.000Z")
		rotateAt := int64(len(costLiveBefore))
		if lineSize(t, trigger) <= rotateAt {
			t.Fatalf("fixture premise: the step append must cross the threshold the cost live file sits at")
		}

		shrinkCaps(t, rotateAt)
		setRetentionNow(t, now)
		shrinkGuard(t, 1)
		runWithDeadline(t, "AppendEvent", func() error { return AppendEvent(dir, trigger) })

		if gens := append(generations(t, dir, "steps", "a"), generations(t, dir, "cost", "a")...); len(gens) != 0 {
			t.Errorf("closed generations left = %v, want none while the live files alone exceed the guard", gens)
		}
		if b, err := os.ReadFile(liveFile(dir, "cost", "a")); err != nil || string(b) != string(costLiveBefore) {
			t.Errorf("the cost live file changed or vanished (err %v); the guard never deletes a live file", err)
		}
	})
}
