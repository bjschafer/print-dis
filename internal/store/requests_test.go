package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bjschafer/print-dis/internal/core"
	"github.com/bjschafer/print-dis/internal/store"
	"github.com/bjschafer/print-dis/internal/store/storetest"
)

func TestRequestLifecycle(t *testing.T) {
	ctx := context.Background()
	s := storetest.New(t)

	admin, err := s.EnsureDevUser(ctx, "Owner@Example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !admin.IsAdmin || *admin.Email != "owner@example.com" {
		t.Fatalf("dev user = %+v", admin)
	}
	if again, err := s.EnsureDevUser(ctx, "owner@example.com"); err != nil || again.ID != admin.ID {
		t.Fatalf("EnsureDevUser not idempotent: %v %v", again, err)
	}
	friend, err := s.CreatePlaceholder(ctx, "Friend", "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePlaceholder(ctx, "Dup", "FRIEND@example.com"); err == nil {
		t.Fatal("duplicate email accepted")
	}

	p := &core.Printer{Name: "H2D", BedX: 325, BedY: 320, BedZ: 325, MultiMaterial: true, Active: true}
	if err := s.SavePrinter(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePrinter(ctx, &core.Printer{Name: "H2D", BedX: 1, BedY: 1, BedZ: 1}); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate printer: %v", err)
	}

	due := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mk := func(title string) *core.Request {
		r := &core.Request{RequesterID: friend.ID, CreatedByID: admin.ID, Title: title, Quantity: 2,
			Status: core.StatusRequested, Timing: core.TimingFirm, NeededBy: &due, Material: "PETG", SizeX: new(10), SizeY: new(20), SizeZ: new(30)}
		if err := s.CreateRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	a, b, c := mk("a"), mk("b"), mk("c")
	if !(a.Position < b.Position && b.Position < c.Position) {
		t.Fatalf("positions %v %v %v", a.Position, b.Position, c.Position)
	}

	got, err := s.GetRequest(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.RequesterName != "Friend" || got.Status != core.StatusRequested || *got.SizeZ != 30 || !got.NeededBy.Equal(due) {
		t.Fatalf("round trip: %+v", got)
	}

	got.PrinterID = &p.ID
	got.Printed = 1
	if err := s.UpdateRequest(ctx, got, admin.ID, "printer -> H2D"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, a.ID, core.StatusPrinting, admin.ID); err != nil {
		t.Fatal(err)
	}
	// Drag c into printing above a.
	if err := s.Move(ctx, c.ID, core.StatusPrinting, []int64{c.ID, a.ID}, admin.ID); err != nil {
		t.Fatal(err)
	}
	printing, err := s.ListRequests(ctx, store.Filter{Statuses: []core.Status{core.StatusPrinting}})
	if err != nil {
		t.Fatal(err)
	}
	if len(printing) != 2 || printing[0].ID != c.ID || printing[1].ID != a.ID || printing[1].PrinterName != "H2D" {
		t.Fatalf("printing column = %+v", printing)
	}
	byPrinter, _ := s.ListRequests(ctx, store.Filter{PrinterID: p.ID})
	if len(byPrinter) != 1 {
		t.Fatalf("printer filter: %d", len(byPrinter))
	}
	sorted, _ := s.ListRequests(ctx, store.Filter{Sort: "title", Desc: true})
	if sorted[0].Title != "c" {
		t.Fatalf("sort: %v", sorted[0].Title)
	}

	if err := s.AddEvent(ctx, a.ID, friend.ID, core.EventComment, "thanks!"); err != nil {
		t.Fatal(err)
	}
	evs, err := s.ListEvents(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []core.EventKind
	for _, e := range evs {
		kinds = append(kinds, e.Kind)
	}
	if len(evs) != 3 || evs[1].Body != "requested -> printing" || evs[2].UserName != "Friend" {
		t.Fatalf("events %v %+v", kinds, evs)
	}
	if _, _, err := s.GetRequestImage(ctx, a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("image: %v", err)
	}
	if _, err := s.GetRequest(ctx, 9999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestReadyMarksEveryCopyPrinted(t *testing.T) {
	ctx := context.Background()
	s := storetest.New(t)
	admin, err := s.EnsureDevUser(ctx, "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(qty, printed int) *core.Request {
		r := &core.Request{RequesterID: admin.ID, CreatedByID: admin.ID, Title: "part", Quantity: qty, Printed: printed,
			Status: core.StatusPrinting, Timing: core.TimingFlexible}
		if err := s.CreateRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	check := func(id int64, wantPrinted int, wantBodies ...string) {
		t.Helper()
		got, err := s.GetRequest(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Printed != wantPrinted {
			t.Errorf("request %d printed = %d, want %d", id, got.Printed, wantPrinted)
		}
		evs, err := s.ListEvents(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var bodies []string
		for _, e := range evs {
			bodies = append(bodies, e.Body)
		}
		if len(bodies) != len(wantBodies) {
			t.Fatalf("request %d events = %q, want %q", id, bodies, wantBodies)
		}
		for i := range bodies {
			if bodies[i] != wantBodies[i] {
				t.Fatalf("request %d events = %q, want %q", id, bodies, wantBodies)
			}
		}
	}

	ready := mk(10, 3)
	if err := s.SetStatus(ctx, ready.ID, core.StatusReady, admin.ID); err != nil {
		t.Fatal(err)
	}
	check(ready.ID, 10, "printing -> ready", "changed printed")
	// Moving back out leaves the count alone.
	if err := s.SetStatus(ctx, ready.ID, core.StatusPrinting, admin.ID); err != nil {
		t.Fatal(err)
	}
	check(ready.ID, 10, "printing -> ready", "changed printed", "ready -> printing")

	dragged := mk(4, 0)
	if err := s.Move(ctx, dragged.ID, core.StatusDelivered, []int64{dragged.ID}, admin.ID); err != nil {
		t.Fatal(err)
	}
	check(dragged.ID, 4, "printing -> delivered", "changed printed")

	done := mk(2, 2)
	if err := s.SetStatus(ctx, done.ID, core.StatusReady, admin.ID); err != nil {
		t.Fatal(err)
	}
	check(done.ID, 2, "printing -> ready")

	cancelled := mk(5, 1)
	if err := s.SetStatus(ctx, cancelled.ID, core.StatusCancelled, admin.ID); err != nil {
		t.Fatal(err)
	}
	check(cancelled.ID, 1, "printing -> cancelled")
}

func TestRequestedInDueDateOrder(t *testing.T) {
	ctx := context.Background()
	s := storetest.New(t)
	admin, err := s.EnsureDevUser(ctx, "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	day := func(d int) *time.Time {
		v := time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC)
		return &v
	}
	mk := func(title string, st core.Status, due *time.Time) *core.Request {
		r := &core.Request{RequesterID: admin.ID, CreatedByID: admin.ID, Title: title, Quantity: 1,
			Status: st, Timing: core.TimingFlexible, NeededBy: due}
		if err := s.CreateRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	column := func(st core.Status, want ...string) {
		t.Helper()
		reqs, err := s.ListRequests(ctx, store.Filter{Statuses: []core.Status{st}})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range reqs {
			got = append(got, r.Title)
		}
		if len(got) != len(want) {
			t.Fatalf("%s = %q, want %q", st, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s = %q, want %q", st, got, want)
			}
		}
	}

	// Undated last; a second card due the same day goes after the first.
	mk("d10", core.StatusRequested, day(10))
	undated := mk("undated", core.StatusRequested, nil)
	mk("d5", core.StatusRequested, day(5))
	mk("d10b", core.StatusRequested, day(10))
	d20 := mk("d20", core.StatusRequested, day(20))
	column(core.StatusRequested, "d5", "d10", "d10b", "d20", "undated")

	// Other columns keep taking cards at the end.
	mk("p20", core.StatusPrinting, day(20))
	mk("p5", core.StatusPrinting, day(5))
	column(core.StatusPrinting, "p20", "p5")

	// Moving into Requested slots the card by its date.
	asked := mk("d7", core.StatusNeedsInfo, day(7))
	if err := s.SetStatus(ctx, asked.ID, core.StatusRequested, admin.ID); err != nil {
		t.Fatal(err)
	}
	column(core.StatusRequested, "d5", "d7", "d10", "d10b", "d20", "undated")

	// A drag sticks: a card dragged to the top stays above new cards unless
	// they are due before every dated card.
	drag := func(id int64, top bool) {
		t.Helper()
		reqs, err := s.ListRequests(ctx, store.Filter{Statuses: []core.Status{core.StatusRequested}})
		if err != nil {
			t.Fatal(err)
		}
		var order []int64
		for _, r := range reqs {
			if r.ID != id {
				order = append(order, r.ID)
			}
		}
		if top {
			order = append([]int64{id}, order...)
		} else {
			order = append(order, id)
		}
		if err := s.Move(ctx, id, core.StatusRequested, order, admin.ID); err != nil {
			t.Fatal(err)
		}
	}
	drag(undated.ID, true)
	mk("d1", core.StatusRequested, day(1))
	column(core.StatusRequested, "d1", "undated", "d5", "d7", "d10", "d10b", "d20")

	// Changing the date of a card in Requested moves it.
	d20.NeededBy = day(6)
	d20.Title = "d6"
	if err := s.UpdateRequest(ctx, d20, admin.ID, "needed by"); err != nil {
		t.Fatal(err)
	}
	column(core.StatusRequested, "d1", "undated", "d5", "d6", "d7", "d10", "d10b")
	// Other edits leave a dragged card where it was put.
	drag(d20.ID, false)
	d20.Notes = "any color"
	if err := s.UpdateRequest(ctx, d20, admin.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	column(core.StatusRequested, "d1", "undated", "d5", "d7", "d10", "d10b", "d6")
}
