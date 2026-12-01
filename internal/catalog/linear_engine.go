package catalog

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Interruption struct {
	ID        string    `json:"id"`
	Programme string    `json:"programme_id"`
	Policy    string    `json:"return_policy"`
	Slot      int       `json:"original_slot"`
	Offset    int64     `json:"original_ms"`
	Cut       time.Time `json:"cut_at"`
	Return    time.Time `json:"return_at"`
	State     string    `json:"status"`
}

func (s *Store) Interrupt(ctx context.Context, actor Identity, ch, id, preview, pm, policy string) (Interruption, error) {
	return transaction(ctx, s, func(tx *sql.Tx) (Interruption, error) {
		var out Interruption
		if err := channelAccess(ctx, tx, actor, ch, false, "owner", "director", "operator"); err != nil {
			return out, err
		}
		c, err := loadCalendar(ctx, tx, actor.Tenant, id, true)
		if err != nil {
			return out, err
		}
		if c.Channel != ch {
			return out, ErrDenied
		}
		if preview != "" {
			err = tx.QueryRowContext(ctx, `SELECT i.id,i.programme_id,i.return_policy,i.original_slot,i.original_ms,i.cut_at,TIMESTAMPADD(MICROSECOND,p.duration_ms*1000,i.cut_at),i.status FROM linear_interrupts i JOIN linear_programmes p ON p.id=i.programme_id WHERE i.id=? AND i.schedule_id=?`, preview, id).Scan(&out.ID, &out.Programme, &out.Policy, &out.Slot, &out.Offset, &out.Cut, &out.Return, &out.State)
			if err != nil {
				return out, missing(err)
			}
			if out.State != "preview" {
				return out, nil
			}
			if c.Next == nil || c.Status != "playing" || c.Index != out.Slot || c.Position != out.Offset || !c.Next.Equal(out.Cut) {
				return out, ErrConflict
			}
			res, err := tx.ExecContext(ctx, "UPDATE linear_schedules SET interruption=? WHERE id=? AND interruption IS NULL", preview, id)
			if err != nil {
				return out, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return out, err
			}
			if n != 1 {
				return out, ErrConflict
			}
			_, err = tx.ExecContext(ctx, "UPDATE linear_interrupts SET status='confirmed' WHERE id=?", preview)
			out.State = "confirmed"
			return out, err
		}
		if policy != "resume" && policy != "next" {
			return out, ErrInvalid
		}
		if c.Status != "playing" || c.Next == nil || c.Index >= len(c.Slots) {
			return out, ErrConflict
		}
		p, err := scanProgramme(tx.QueryRowContext(ctx, programmeSelect+" WHERE p.id=? AND p.tenant=? AND p.channel=? AND r.state IN ('published','superseded')", pm, actor.Tenant, ch))
		if err != nil {
			return out, err
		}
		end := c.Next.Add(time.Duration(p.Duration) * time.Millisecond)
		if c.Next.Before(p.From) || end.After(p.Until) {
			return out, ErrConflict
		}
		out = Interruption{key(), pm, policy, c.Index, c.Position, *c.Next, end, "preview"}
		_, err = tx.ExecContext(ctx, "INSERT INTO linear_interrupts(id,schedule_id,programme_id,original_slot,original_ms,cut_at,return_policy,actor) VALUES(?,?,?,?,?,?,?,?)", out.ID, id, pm, out.Slot, out.Offset, out.Cut, policy, actor.Label)
		return out, err
	})
}

type linearChunk struct {
	Programme string
	Offset    int64
	Duration  int
	Total     int64
	Allowed   bool
}

func chunkAt(ctx context.Context, tx *sql.Tx, pm string, pos int64, at time.Time) (linearChunk, error) {
	chunk := linearChunk{Programme: pm, Offset: pos}
	err := tx.QueryRowContext(ctx, `SELECT f.duration_ms,p.duration_ms,(p.rights_from<=? AND p.rights_until>=TIMESTAMPADD(MICROSECOND,f.duration_ms*1000,?)
		AND r.state IN ('published','superseded') AND b.state='ready' AND (JSON_UNQUOTE(JSON_EXTRACT(j.spec,'$.kind'))<>'replay' OR rec.state='published'))
		FROM linear_parts f JOIN linear_programmes p ON p.id=f.programme_id JOIN blobs b ON b.blob_key=f.blob_key JOIN post_releases r ON r.id=p.release_id
		JOIN post_jobs j ON j.id=r.job_id JOIN post_sources src ON src.id=r.source_id JOIN recordings rec ON rec.id=src.recording_id WHERE f.programme_id=? AND f.pos_ms=?`, at, at, pm, pos).Scan(&chunk.Duration, &chunk.Total, &chunk.Allowed)
	return chunk, missing(err)
}
func (s *Store) TickPlayout(ctx context.Context, node string, now time.Time) error {
	if !identifier.MatchString(node) {
		return ErrInvalid
	}
	now = utcMS(now)
	rows, err := s.db.QueryContext(ctx, `SELECT tenant,id FROM linear_schedules WHERE status IN ('approved','playing') AND next_at<=? AND (lease_until IS NULL OR lease_until<=? OR node=?) ORDER BY next_at,id LIMIT 128`, now, now, node)
	if err != nil {
		return err
	}
	var candidates [][2]string
	for rows.Next() {
		var a [2]string
		if err = rows.Scan(&a[0], &a[1]); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var first error
	for _, a := range candidates {
		_, err := transaction(ctx, s, func(tx *sql.Tx) (bool, error) { return true, emitLinearPart(ctx, tx, a[0], a[1], node, now) })
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}
func emitLinearPart(ctx context.Context, tx *sql.Tx, tenant, id, node string, now time.Time) error {
	c, err := loadCalendar(ctx, tx, tenant, id, true)
	if err != nil {
		return err
	}
	var owner, interrupt string
	var lease *time.Time
	if err = tx.QueryRowContext(ctx, "SELECT node,lease_until,COALESCE(interruption,'') FROM linear_schedules WHERE id=?", id).Scan(&owner, &lease, &interrupt); err != nil {
		return err
	}
	if c.Next == nil || c.Next.After(now) || c.Status == "finished" || (owner != node && lease != nil && lease.After(now)) {
		return nil
	}
	idx, pos := c.Index, c.Position
	expected := *c.Next
	// A node that never aired a complete expired slot records a miss instead of manufacturing historical playback.
	for idx < len(c.Slots) && pos == 0 && interrupt == "" {
		slot := c.Slots[idx]
		finish := expected.Add(time.Duration(slot.Duration) * time.Millisecond)
		if now.Before(finish) {
			break
		}
		if _, err = tx.ExecContext(ctx, "INSERT IGNORE INTO linear_makeups(schedule_id,ordinal) VALUES(?,?)", id, idx); err != nil {
			return err
		}
		idx++
		expected = finish
	}
	if idx >= len(c.Slots) {
		_, err = tx.ExecContext(ctx, "UPDATE linear_schedules SET status='finished',next_at=NULL,lease_until=NULL,slot_index=? WHERE id=?", idx, id)
		return err
	}
	pm, kind, source := c.Slots[idx].Programme, "scheduled", pos
	if interrupt != "" {
		err = tx.QueryRowContext(ctx, "SELECT programme_id,source_ms FROM linear_interrupts WHERE id=? AND schedule_id=? AND status IN ('confirmed','playing')", interrupt, id).Scan(&pm, &source)
		if err != nil {
			return err
		}
		kind = "interrupt"
	}
	// Preserve the media clock during ordinary scheduler jitter. A larger outage is a real discontinuity.
	at := expected
	if now.Sub(at) > time.Second {
		at = now
	}
	chunk, err := chunkAt(ctx, tx, pm, source, now)
	if err != nil {
		return err
	}
	originalDuration := chunk.Duration
	if !chunk.Allowed {
		if kind == "interrupt" {
			if _, err = tx.ExecContext(ctx, "UPDATE linear_interrupts SET status='done' WHERE id=?", interrupt); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, "UPDATE linear_schedules SET interruption=NULL WHERE id=?", id)
			return err
		}
		if c.Filler != "" {
			var cursor int64
			err = tx.QueryRowContext(ctx, `SELECT MOD(a.source_ms+a.duration_ms,p.duration_ms) FROM linear_asrun a JOIN linear_programmes p ON p.id=a.programme_id WHERE a.schedule_id=? AND a.sequence_no=? AND a.kind='filler' AND a.programme_id=?`, id, c.Sequence-1, c.Filler).Scan(&cursor)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			chunk, err = chunkAt(ctx, tx, c.Filler, cursor, now)
			if err != nil {
				return err
			}
			kind = "filler"
		}
		if !chunk.Allowed {
			_, err = tx.ExecContext(ctx, "INSERT IGNORE INTO linear_makeups(schedule_id,ordinal) VALUES(?,?)", id, idx)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, "UPDATE linear_schedules SET slot_index=?,source_ms=0,next_at=GREATEST(TIMESTAMPADD(MICROSECOND,?,?),?) WHERE id=?", idx+1, (c.Slots[idx].Duration-pos)*1000, at, now, id)
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT IGNORE INTO linear_makeups(schedule_id,ordinal) VALUES(?,?)", id, idx); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO linear_asrun(schedule_id,sequence_no,slot_index,programme_id,source_ms,duration_ms,kind,starts,emitted,node) VALUES(?,?,?,?,?,?,?,?,?,?)`, id, c.Sequence, idx, chunk.Programme, chunk.Offset, chunk.Duration, kind, at, now, node)
	if err != nil {
		return err
	}
	if kind == "interrupt" {
		source += int64(chunk.Duration)
		state := "playing"
		nextPolicy := ""
		if source >= chunk.Total {
			state = "done"
			if err = tx.QueryRowContext(ctx, "SELECT return_policy FROM linear_interrupts WHERE id=?", interrupt).Scan(&nextPolicy); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE linear_interrupts SET status=?,source_ms=? WHERE id=?", state, source, interrupt); err != nil {
			return err
		}
		if state == "done" {
			interrupt = ""
			if nextPolicy == "next" {
				if _, err = tx.ExecContext(ctx, "INSERT IGNORE INTO linear_makeups(schedule_id,ordinal) VALUES(?,?)", id, idx); err != nil {
					return err
				}
				idx++
				pos = 0
			}
		}
	} else {
		pos += int64(originalDuration)
		if pos >= c.Slots[idx].Duration {
			idx++
			pos = 0
		}
	}
	next := at.Add(time.Duration(chunk.Duration) * time.Millisecond)
	_, err = tx.ExecContext(ctx, `UPDATE linear_schedules SET status='playing',slot_index=?,source_ms=?,next_sequence=next_sequence+1,next_at=?,node=?,lease_until=?,interruption=NULLIF(?,'') WHERE id=?`, idx, pos, next, node, next.Add(750*time.Millisecond), interrupt, id)
	return err
}
