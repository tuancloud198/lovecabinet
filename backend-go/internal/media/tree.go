package media

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"lovecabinet/api/internal/core"
)

// Django deletes related rows in Python (the database has no ON DELETE CASCADE), and a memory's pre_delete
// signal takes its points back. DeleteTree does the same for a cabinet, a jar or a memory, the way
// common.deletion.delete_with_photos does: the photos' S3 objects first, then one transaction.
type Kind string

const (
	Cabinet Kind = "cabinet"
	Jar     Kind = "jar"
	Memory  Kind = "memory"
)

func memoriesOf(kind Kind) string {
	switch kind {
	case Cabinet:
		return `SELECT m.id FROM memories_memory m JOIN jars_jar j ON j.id = m.jar_id WHERE j.cabinet_id = $1`
	case Jar:
		return `SELECT m.id FROM memories_memory m WHERE m.jar_id = $1`
	}
	return `SELECT m.id FROM memories_memory m WHERE m.id = $1`
}

func DeleteTree(ctx context.Context, app *core.App, kind Kind, id int64) error {
	photos, err := Load(ctx, app.DB, `p.memory_id IN (`+memoriesOf(kind)+`)`, id)
	if err != nil {
		return err
	}
	for _, p := range photos {
		if err := DeleteObjects(ctx, app, p); err != nil {
			return err
		}
	}
	return core.InTx(ctx, app.DB, func(tx pgx.Tx) error {
		if err := DeleteMemoriesTx(ctx, tx, app.Cfg, memoriesOf(kind), id); err != nil {
			return err
		}
		switch kind {
		case Cabinet:
			if _, err := tx.Exec(ctx, `DELETE FROM jars_jar WHERE cabinet_id = $1`, id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `DELETE FROM cabinets_cabinet WHERE id = $1`, id)
			return err
		case Jar:
			_, err := tx.Exec(ctx, `DELETE FROM jars_jar WHERE id = $1`, id)
			return err
		}
		return nil
	})
}

// DeleteMemoriesTx deletes the memories selected by idsSQL (one $1 argument) with their photos rows,
// comments and likes, taking back the points each one earned (memories.models.memory_deleted).
func DeleteMemoriesTx(ctx context.Context, tx pgx.Tx, cfg core.Config, idsSQL string, arg any) error {
	rows, err := tx.Query(ctx, `SELECT m.id, m.points_awarded, m.created_at, c.couple_id FROM memories_memory m
		JOIN jars_jar j ON j.id = m.jar_id JOIN cabinets_cabinet c ON c.id = j.cabinet_id WHERE m.id IN (`+idsSQL+`) ORDER BY m.id`, arg)
	if err != nil {
		return err
	}
	type gone struct {
		id, points, couple int64
		created            time.Time
	}
	var list []gone
	for rows.Next() {
		var g gone
		if err := rows.Scan(&g.id, &g.points, &g.created, &g.couple); err != nil {
			rows.Close()
			return err
		}
		list = append(list, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(list) == 0 {
		return nil
	}
	ids := make([]int64, len(list))
	for i, g := range list {
		ids[i] = g.id
		if err := core.TakeBack(ctx, tx, g.couple, g.points, cfg.LocalDate(g.created)); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`DELETE FROM photos_photo WHERE memory_id = ANY($1)`,
		`DELETE FROM memories_comment WHERE memory_id = ANY($1)`,
		`DELETE FROM memories_reaction WHERE memory_id = ANY($1)`,
		`DELETE FROM memories_memory WHERE id = ANY($1)`,
	} {
		if _, err := tx.Exec(ctx, q, ids); err != nil {
			return err
		}
	}
	return nil
}
