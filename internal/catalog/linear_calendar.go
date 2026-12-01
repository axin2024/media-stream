package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"
)

type LinearSlot struct {
	Programme string    `json:"programme_id"`
	Starts    time.Time `json:"starts"`
	Duration  int64     `json:"duration_ms,omitempty"`
	Title     string    `json:"title,omitempty"`
}
type CalendarInput struct {
	Request string       `json:"request_key"`
	Zone    string       `json:"time_zone"`
	Starts  time.Time    `json:"starts"`
	Ends    time.Time    `json:"ends"`
	Filler  string       `json:"filler,omitempty"`
	Slots   []LinearSlot `json:"slots"`
}
type CalendarIssue struct {
	Kind     string    `json:"kind"`
	At       time.Time `json:"at"`
	Duration int64     `json:"duration_ms"`
	Slot     int       `json:"slot"`
	Blocks   bool      `json:"blocks_approval"`
}
type LinearCalendar struct {
	CalendarInput
	ID       string          `json:"id"`
	Channel  string          `json:"channel"`
	Status   string          `json:"status"`
	Revision int             `json:"revision"`
	Issues   []CalendarIssue `json:"issues"`
	Next     *time.Time      `json:"next_at,omitempty"`
	Index    int             `json:"current_slot"`
	Position int64           `json:"source_ms"`
	Sequence int             `json:"next_sequence"`
}
type linearQuerier interface {
	queryer
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) CalendarIndex(ctx context.Context, actor Identity, ch string) ([]LinearCalendar, error) {
	if err := channelAccess(ctx, s.db, actor, ch, false, "owner", "director", "editor", "operator"); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id,zone,starts,ends,status,revision FROM linear_schedules WHERE tenant=? AND channel=? ORDER BY starts DESC,id LIMIT 200", actor.Tenant, ch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []LinearCalendar{}
	for rows.Next() {
		var c LinearCalendar
		if err = rows.Scan(&c.ID, &c.Zone, &c.Starts, &c.Ends, &c.Status, &c.Revision); err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

func loadCalendar(ctx context.Context, db linearQuerier, tenant, id string, lock bool) (LinearCalendar, error) {
	var c LinearCalendar
	q := `SELECT id,channel,request_key,zone,starts,ends,COALESCE(filler,''),status,revision,next_at,slot_index,source_ms,next_sequence FROM linear_schedules WHERE tenant=? AND id=?`
	if lock {
		q += " FOR UPDATE"
	}
	err := db.QueryRowContext(ctx, q, tenant, id).Scan(&c.ID, &c.Channel, &c.Request, &c.Zone, &c.Starts, &c.Ends, &c.Filler, &c.Status, &c.Revision, &c.Next, &c.Index, &c.Position, &c.Sequence)
	if err != nil {
		return c, missing(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT s.programme_id,s.starts,p.duration_ms,p.title FROM linear_slots s JOIN linear_programmes p ON p.id=s.programme_id WHERE s.schedule_id=? ORDER BY s.ordinal`, id)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	c.Slots = []LinearSlot{}
	for rows.Next() {
		var slot LinearSlot
		if err = rows.Scan(&slot.Programme, &slot.Starts, &slot.Duration, &slot.Title); err != nil {
			return c, err
		}
		c.Slots = append(c.Slots, slot)
	}
	return c, rows.Err()
}
func calendarIssues(ctx context.Context, db queryer, tenant string, c LinearCalendar) ([]CalendarIssue, error) {
	issues := []CalendarIssue{}
	cursor := c.Starts
	add := func(kind string, at time.Time, ms int64, i int, block bool) {
		issues = append(issues, CalendarIssue{kind, at, ms, i, block})
	}
	var overlap bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM linear_schedules WHERE tenant=? AND channel=? AND id<>? AND status IN ('approved','playing') AND starts<? AND ends>?)", tenant, c.Channel, c.ID, c.Ends, c.Starts).Scan(&overlap)
	if err != nil {
		return nil, err
	}
	if overlap {
		add("channel_conflict", c.Starts, 0, -1, true)
	}
	var inside bool
	if err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM channels WHERE tenant=? AND channel=? AND available_from<=? AND available_until>=?)", tenant, c.Channel, c.Starts, c.Ends).Scan(&inside); err != nil {
		return nil, err
	}
	if !inside {
		add("channel_window", c.Starts, 0, -1, true)
	}
	var fOK bool
	if c.Filler != "" {
		err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM linear_programmes p JOIN post_releases r ON r.id=p.release_id WHERE p.id=? AND p.tenant=? AND p.channel=? AND p.rights_from<=? AND p.rights_until>=? AND r.state IN ('published','superseded'))`, c.Filler, tenant, c.Channel, c.Starts, c.Ends).Scan(&fOK)
		if err != nil {
			return nil, err
		}
		if !fOK {
			add("filler_rights", c.Starts, 0, -1, true)
		}
	}
	for i, slot := range c.Slots {
		end := slot.Starts.Add(time.Duration(slot.Duration) * time.Millisecond)
		if slot.Starts.After(cursor) {
			add("gap", cursor, slot.Starts.Sub(cursor).Milliseconds(), i, true)
		}
		if slot.Starts.Before(cursor) {
			add("overlap", slot.Starts, cursor.Sub(slot.Starts).Milliseconds(), i, true)
		}
		if end.After(c.Ends) {
			add("past_end", c.Ends, end.Sub(c.Ends).Milliseconds(), i, true)
		}
		var from, until time.Time
		var state string
		err = db.QueryRowContext(ctx, "SELECT p.rights_from,p.rights_until,r.state FROM linear_programmes p JOIN post_releases r ON r.id=p.release_id WHERE p.id=? AND p.tenant=? AND p.channel=?", slot.Programme, tenant, c.Channel).Scan(&from, &until, &state)
		if err != nil {
			return nil, missing(err)
		}
		if slot.Starts.Before(from) || end.After(until) || state == "withdrawn" {
			at := slot.Starts
			if until.After(at) && until.Before(end) {
				at = until
			}
			add("rights_window", at, end.Sub(at).Milliseconds(), i, !fOK)
		}
		if end.After(cursor) {
			cursor = end
		}
	}
	if cursor.Before(c.Ends) {
		add("gap", cursor, c.Ends.Sub(cursor).Milliseconds(), len(c.Slots), true)
	}
	return issues, nil
}
func (s *Store) SaveCalendar(ctx context.Context, actor Identity, ch, id string, rev int, in CalendarInput) (LinearCalendar, error) {
	in.Starts, in.Ends = utcMS(in.Starts), utcMS(in.Ends)
	if !requestKey.MatchString(in.Request) || in.Zone == "" || in.Zone == "Local" || len(in.Zone) > 80 || in.Starts.Year() < 2000 || in.Ends.Year() > 2099 || !in.Starts.Before(in.Ends) || in.Ends.Sub(in.Starts) > 7*24*time.Hour || len(in.Slots) > 500 {
		return LinearCalendar{}, ErrInvalid
	}
	if _, err := time.LoadLocation(in.Zone); err != nil {
		return LinearCalendar{}, ErrInvalid
	}
	for i := range in.Slots {
		in.Slots[i].Starts = utcMS(in.Slots[i].Starts)
		in.Slots[i].Duration = 0
		in.Slots[i].Title = ""
	}
	sort.SliceStable(in.Slots, func(i, j int) bool { return in.Slots[i].Starts.Before(in.Slots[j].Starts) })
	raw, err := json.Marshal(in)
	if err != nil {
		return LinearCalendar{}, err
	}
	digest := sha256.Sum256(raw)
	return transaction(ctx, s, func(tx *sql.Tx) (LinearCalendar, error) {
		if err := channelAccess(ctx, tx, actor, ch, true, "owner", "editor", "director"); err != nil {
			return LinearCalendar{}, err
		}
		var availableFrom, availableUntil time.Time
		if err := tx.QueryRowContext(ctx, "SELECT available_from,available_until FROM channels WHERE tenant=? AND channel=?", actor.Tenant, ch).Scan(&availableFrom, &availableUntil); err != nil {
			return LinearCalendar{}, err
		}
		if in.Starts.Before(availableFrom) || in.Ends.After(availableUntil) {
			return LinearCalendar{}, ErrConflict
		}
		if in.Filler != "" {
			if _, err := scanProgramme(tx.QueryRowContext(ctx, programmeSelect+" WHERE p.id=? AND p.tenant=? AND p.channel=?", in.Filler, actor.Tenant, ch)); err != nil {
				return LinearCalendar{}, err
			}
		}
		if id == "" {
			var previous []byte
			err := tx.QueryRowContext(ctx, "SELECT id,spec_digest FROM linear_schedules WHERE tenant=? AND channel=? AND request_key=?", actor.Tenant, ch, in.Request).Scan(&id, &previous)
			if err == nil {
				if !bytes.Equal(previous, digest[:]) {
					return LinearCalendar{}, ErrConflict
				}
				c, err := loadCalendar(ctx, tx, actor.Tenant, id, false)
				if err == nil {
					c.Issues, err = calendarIssues(ctx, tx, actor.Tenant, c)
				}
				return c, err
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return LinearCalendar{}, err
			}
			id = key()
			_, err = tx.ExecContext(ctx, `INSERT INTO linear_schedules(id,tenant,channel,zone,starts,ends,filler,request_key,spec_digest,created_by) VALUES(?,?,?,?,?,?,NULLIF(?,''),?,?,?)`, id, actor.Tenant, ch, in.Zone, in.Starts, in.Ends, in.Filler, in.Request, digest[:], actor.Label)
			if err != nil {
				return LinearCalendar{}, err
			}
		} else {
			c, err := loadCalendar(ctx, tx, actor.Tenant, id, true)
			if err != nil {
				return c, err
			}
			if c.Channel != ch {
				return c, ErrDenied
			}
			if c.Status != "draft" || c.Revision != rev {
				return c, ErrConflict
			}
			if _, err = tx.ExecContext(ctx, `UPDATE linear_schedules SET zone=?,starts=?,ends=?,filler=NULLIF(?,''),revision=revision+1 WHERE id=?`, in.Zone, in.Starts, in.Ends, in.Filler, id); err != nil {
				return c, err
			}
			if _, err = tx.ExecContext(ctx, "DELETE FROM linear_slots WHERE schedule_id=?", id); err != nil {
				return c, err
			}
		}
		for i, slot := range in.Slots {
			var pm string
			err := tx.QueryRowContext(ctx, "SELECT id FROM linear_programmes WHERE id=? AND tenant=? AND channel=?", slot.Programme, actor.Tenant, ch).Scan(&pm)
			if err != nil {
				return LinearCalendar{}, missing(err)
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO linear_slots(schedule_id,ordinal,programme_id,starts) VALUES(?,?,?,?)", id, i, pm, slot.Starts); err != nil {
				return LinearCalendar{}, err
			}
		}
		c, err := loadCalendar(ctx, tx, actor.Tenant, id, false)
		if err == nil {
			c.Issues, err = calendarIssues(ctx, tx, actor.Tenant, c)
		}
		return c, err
	})
}
func (s *Store) ApproveCalendar(ctx context.Context, actor Identity, ch, id string, rev int) (LinearCalendar, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (LinearCalendar, error) {
		if err := channelAccess(ctx, tx, actor, ch, true, "owner", "director"); err != nil {
			return LinearCalendar{}, err
		}
		c, err := loadCalendar(ctx, tx, actor.Tenant, id, true)
		if err != nil {
			return c, err
		}
		if c.Channel != ch {
			return c, ErrDenied
		}
		if c.Status == "approved" && c.Revision == rev+1 {
			return c, nil
		}
		if c.Status != "draft" || c.Revision != rev {
			return c, ErrConflict
		}
		c.Issues, err = calendarIssues(ctx, tx, actor.Tenant, c)
		if err != nil {
			return c, err
		}
		for _, issue := range c.Issues {
			if issue.Blocks {
				return c, ErrConflict
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE linear_schedules SET status='approved',next_at=starts,approved_by=?,revision=revision+1 WHERE id=?", actor.Label, id); err != nil {
			return c, err
		}
		return loadCalendar(ctx, tx, actor.Tenant, id, false)
	})
}
