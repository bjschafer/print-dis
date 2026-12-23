package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/bjschafer/print-dis/internal/core"
)

// requestCols excludes source_image, which is fetched separately.
const requestCols = `r.id, r.requester_id, r.created_by_id, r.title, r.quantity, r.printed_count, r.status, r.needed_by,
	r.timing, r.notes, r.source_url, r.source_title, r.source_image_type, r.material, r.colors,
	r.needs_multi_material, r.needs_enclosure,
	r.size_x_mm, r.size_y_mm, r.size_z_mm, r.printer_id, r.position, r.created_at, r.updated_at,
	r.project, r.external_key, r.manyfold_id, r.manyfold_name,
	u.name, coalesce(p.name, ''), (r.source_image is not null)`

const requestFrom = ` from requests r join users u on u.id = r.requester_id left join printers p on p.id = r.printer_id`

func scanRequest(row pgx.Row) (*core.Request, error) {
	var r core.Request
	var hasImage bool
	err := row.Scan(&r.ID, &r.RequesterID, &r.CreatedByID, &r.Title, &r.Quantity, &r.Printed, &r.Status, &r.NeededBy,
		&r.Timing, &r.Notes, &r.SourceURL, &r.SourceTitle, &r.SourceImageType, &r.Material, &r.Colors,
		&r.NeedsMultiMaterial, &r.NeedsEnclosure,
		&r.SizeX, &r.SizeY, &r.SizeZ, &r.PrinterID, &r.Position, &r.CreatedAt, &r.UpdatedAt,
		&r.Project, &r.Key, &r.ManyfoldID, &r.ManyfoldName,
		&r.RequesterName, &r.PrinterName, &hasImage)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if hasImage && r.SourceImageType == nil {
		t := "application/octet-stream"
		r.SourceImageType = &t
	} else if !hasImage {
		r.SourceImageType = nil
	}
	return &r, err
}

// colorsParam is cs for the not-null jsonb colors column: never JSON null.
func colorsParam(cs []core.ColorChoice) []core.ColorChoice {
	if cs == nil {
		return []core.ColorChoice{}
	}
	return cs
}

// Filter narrows a request listing. Zero values mean "no constraint".
type Filter struct {
	RequesterID int64
	PrinterID   int64
	Material    string
	Statuses    []core.Status
	// Project keeps only that project's requests; NoProject keeps only
	// requests in none; ExceptProject leaves that project's out.
	Project       string
	NoProject     bool
	ExceptProject string
	// Key keeps only the request filed with that key.
	Key string
	// Sort is a column key from SortColumns; empty means board order.
	Sort string
	Desc bool
}

// SortColumns maps the sort keys accepted from the UI to SQL.
var SortColumns = map[string]string{
	"title":     "lower(r.title)",
	"requester": "lower(u.name)",
	"status":    "r.status",
	"needed_by": "r.needed_by",
	"created":   "r.created_at",
	"updated":   "r.updated_at",
	"printer":   "lower(p.name)",
	"material":  "lower(r.material)",
	"project":   "lower(nullif(r.project, ''))",
}

func (s *Store) ListRequests(ctx context.Context, f Filter) ([]core.Request, error) {
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.RequesterID != 0 {
		add("r.requester_id = $%d", f.RequesterID)
	}
	if f.PrinterID != 0 {
		add("r.printer_id = $%d", f.PrinterID)
	}
	if f.Material != "" {
		add("lower(r.material) = lower($%d)", f.Material)
	}
	switch {
	case f.Project != "":
		add("r.project = $%d", f.Project)
	case f.NoProject:
		where = append(where, "r.project = ''")
	case f.ExceptProject != "":
		add("r.project <> $%d", f.ExceptProject)
	}
	if f.Key != "" {
		add("r.external_key = $%d", f.Key)
	}
	if len(f.Statuses) > 0 {
		ss := make([]string, len(f.Statuses))
		for i, st := range f.Statuses {
			ss[i] = string(st)
		}
		add("r.status::text = any($%d)", ss)
	}
	q := `select ` + requestCols + requestFrom
	if len(where) > 0 {
		q += " where " + strings.Join(where, " and ")
	}
	if col, ok := SortColumns[f.Sort]; ok {
		dir := " asc nulls last"
		if f.Desc {
			dir = " desc nulls last"
		}
		q += " order by " + col + dir + ", r.id"
	} else {
		q += " order by r.position, r.id"
	}
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Request
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// ListMaterials returns the distinct non-empty materials in use, for filters.
func (s *Store) ListMaterials(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `select distinct material from requests where material <> '' order by 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ListProjects returns the distinct projects in use, for filters and the form.
func (s *Store) ListProjects(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `select distinct project from requests where project <> '' order by 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) GetRequest(ctx context.Context, id int64) (*core.Request, error) {
	return scanRequest(s.Pool.QueryRow(ctx, `select `+requestCols+requestFrom+` where r.id = $1`, id))
}

// GetRequestByKey returns the request filed with key, or ErrNotFound.
func (s *Store) GetRequestByKey(ctx context.Context, key string) (*core.Request, error) {
	return scanRequest(s.Pool.QueryRow(ctx, `select `+requestCols+requestFrom+` where r.external_key = $1`, key))
}

// GetRequestImage returns the stored thumbnail and its content type.
func (s *Store) GetRequestImage(ctx context.Context, id int64) ([]byte, string, error) {
	var img []byte
	var typ *string
	err := s.Pool.QueryRow(ctx, `select source_image, source_image_type from requests where id = $1`, id).Scan(&img, &typ)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && img == nil) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	t := "application/octet-stream"
	if typ != nil {
		t = *typ
	}
	return img, t, nil
}

// slotPosition is where a request due neededBy goes when it enters column
// status: in Requested, just after the last card (in board order) due the
// same day or earlier, or at the top when there is none; everywhere else,
// and when it has no date, at the end. Cards dragged to the top stay above
// it unless it is due before every dated card. Request id, if already in the
// column, is left out of the comparison.
func slotPosition(ctx context.Context, tx pgx.Tx, status core.Status, neededBy *time.Time, id int64) (float64, error) {
	if status != core.StatusRequested {
		neededBy = nil
	}
	var pos float64
	err := tx.QueryRow(ctx, `
		with col as (select position, needed_by from requests where status = $1 and id <> $3),
		prev as (select max(position) as p from col where needed_by <= $2::date)
		select case
			when $2::date is null then coalesce((select max(position) from col), 0) + 1
			when prev.p is null then coalesce((select min(position) from col), 2) - 1
			else coalesce((prev.p + (select min(position) from col where position > prev.p)) / 2, prev.p + 1)
		end from prev`, status, neededBy, id).Scan(&pos)
	return pos, err
}

// CreateRequest inserts each request where slotPosition puts it, in one
// transaction, and fills in their IDs and timestamps. It returns
// ErrDuplicate when a request's Key is already taken.
func (s *Store) CreateRequest(ctx context.Context, rs ...*core.Request) error {
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		for _, r := range rs {
			pos, err := slotPosition(ctx, tx, r.Status, r.NeededBy, 0)
			if err != nil {
				return err
			}
			err = tx.QueryRow(ctx, `
				insert into requests (requester_id, created_by_id, title, quantity, printed_count, status, needed_by, timing, notes,
					source_url, source_title, source_image, source_image_type, material, colors,
					needs_multi_material, needs_enclosure, size_x_mm, size_y_mm, size_z_mm,
					printer_id, project, external_key, manyfold_id, manyfold_name, position)
				values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26)
				returning id, position, created_at, updated_at`,
				r.RequesterID, r.CreatedByID, r.Title, r.Quantity, r.Printed, r.Status, r.NeededBy, r.Timing, r.Notes,
				r.SourceURL, r.SourceTitle, r.SourceImage, r.SourceImageType, r.Material, colorsParam(r.Colors),
				r.NeedsMultiMaterial, r.NeedsEnclosure, r.SizeX, r.SizeY, r.SizeZ,
				r.PrinterID, r.Project, r.Key, r.ManyfoldID, r.ManyfoldName, pos,
			).Scan(&r.ID, &r.Position, &r.CreatedAt, &r.UpdatedAt)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if isUniqueViolation(err) {
		return ErrDuplicate
	}
	return err
}

// UpdateRequest writes every editable column (not status or position) and
// records an edit event with summary as its body, in one transaction. A
// request in Requested whose date changed is moved to its new slot
// (slotPosition).
func (s *Store) UpdateRequest(ctx context.Context, r *core.Request, byUser int64, summary string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var status core.Status
		var redated bool
		err := tx.QueryRow(ctx, `select status, needed_by is distinct from $2::date from requests where id = $1 for update`,
			r.ID, r.NeededBy).Scan(&status, &redated)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update requests set requester_id=$2, title=$3, quantity=$4, printed_count=$5, needed_by=$6, timing=$7, notes=$8,
				source_url=$9, source_title=$10, material=$11, colors=$12,
				needs_multi_material=$13, needs_enclosure=$14,
				size_x_mm=$15, size_y_mm=$16, size_z_mm=$17, printer_id=$18, project=$19,
				manyfold_id=$20, manyfold_name=$21, updated_at=now()
			where id=$1`,
			r.ID, r.RequesterID, r.Title, r.Quantity, r.Printed, r.NeededBy, r.Timing, r.Notes,
			r.SourceURL, r.SourceTitle, r.Material, colorsParam(r.Colors),
			r.NeedsMultiMaterial, r.NeedsEnclosure,
			r.SizeX, r.SizeY, r.SizeZ, r.PrinterID, r.Project, r.ManyfoldID, r.ManyfoldName); err != nil {
			return err
		}
		if redated && status == core.StatusRequested {
			pos, err := slotPosition(ctx, tx, status, r.NeededBy, r.ID)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update requests set position = $2 where id = $1`, r.ID, pos); err != nil {
				return err
			}
		}
		if summary == "" {
			return nil
		}
		return addEvent(ctx, tx, r.ID, byUser, core.EventEdit, summary)
	})
}

// SetStatus changes status, puts the request where slotPosition says in the
// new column, and records a status event. Moving into ready or delivered also marks
// every copy printed (core.CompletesPrinting), with its own edit event.
func (s *Store) SetStatus(ctx context.Context, id int64, to core.Status, byUser int64) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		return setStatus(ctx, tx, id, to, byUser)
	})
}

func setStatus(ctx context.Context, tx pgx.Tx, id int64, to core.Status, byUser int64) error {
	var from core.Status
	var quantity, printed int
	var neededBy *time.Time
	if err := tx.QueryRow(ctx, `select status, quantity, printed_count, needed_by from requests where id = $1 for update`, id).
		Scan(&from, &quantity, &printed, &neededBy); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if from == to {
		return nil
	}
	pos, err := slotPosition(ctx, tx, to, neededBy, id)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update requests set status = $2, updated_at = now(), position = $3 where id = $1`,
		id, to, pos); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, id, byUser, core.EventStatus, core.StatusChangeBody(from, to)); err != nil {
		return err
	}
	if !core.CompletesPrinting(to) || printed >= quantity {
		return nil
	}
	if _, err := tx.Exec(ctx, `update requests set printed_count = quantity where id = $1`, id); err != nil {
		return err
	}
	return addEvent(ctx, tx, id, byUser, core.EventEdit, "changed printed")
}

// Move puts request id into column to, ordering that column as order (a list
// of request ids, which should include id). Ids not in the column are ignored.
func (s *Store) Move(ctx context.Context, id int64, to core.Status, order []int64, byUser int64) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := setStatus(ctx, tx, id, to, byUser); err != nil {
			return err
		}
		for i, rid := range order {
			if _, err := tx.Exec(ctx, `update requests set position = $2 where id = $1 and status = $3`, rid, float64(i+1), to); err != nil {
				return err
			}
		}
		return nil
	})
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func addEvent(ctx context.Context, q execer, requestID, userID int64, kind core.EventKind, body string) error {
	_, err := q.Exec(ctx, `insert into request_events (request_id, user_id, kind, body) values ($1,$2,$3,$4)`,
		requestID, userID, string(kind), body)
	return err
}

// AddEvent records a comment, file or other event.
func (s *Store) AddEvent(ctx context.Context, requestID, userID int64, kind core.EventKind, body string) error {
	return addEvent(ctx, s.Pool, requestID, userID, kind, body)
}

func (s *Store) ListEvents(ctx context.Context, requestID int64) ([]core.Event, error) {
	rows, err := s.Pool.Query(ctx, `
		select e.id, e.request_id, e.user_id, u.name, e.kind, e.body, e.created_at
		from request_events e join users u on u.id = e.user_id
		where e.request_id = $1 order by e.created_at, e.id`, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Event
	for rows.Next() {
		var e core.Event
		if err := rows.Scan(&e.ID, &e.RequestID, &e.UserID, &e.UserName, &e.Kind, &e.Body, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
