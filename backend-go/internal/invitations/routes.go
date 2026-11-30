// Package invitations ports backend/couple_invitations (see backend-go/PORTING.md): inviting someone by
// their tag, the pending invitations (received / sent), accepting (which makes the couple, both memberships
// and the first cabinet) and declining.
package invitations

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/users"
)

// expiry is models.expiry: an invitation is valid for 2 days.
const expiry = 2 * 24 * time.Hour

// Register adds this module's endpoints.
func Register(app *core.App, mux *http.ServeMux) {
	app.Route(mux, "/api/couple-invitations/{$}", core.Authenticated, map[string]core.Handler{"GET": list, "POST": create})
	app.Route(mux, "/api/couple-invitations/{id}/accept/{$}", core.Authenticated, map[string]core.Handler{"POST": accept})
	app.Route(mux, "/api/couple-invitations/{id}/decline/{$}", core.Authenticated, map[string]core.Handler{"POST": decline})
}

type person struct {
	ID          int64
	DisplayName string
	Tag         string
}

func (p person) json() map[string]any {
	return map[string]any{"id": p.ID, "display_name": p.DisplayName, "tag": p.Tag}
}

type invitation struct {
	ID        int64
	CreatedAt time.Time
	ExpiresAt time.Time
	Sender    person
	Recipient person
}

// invitationJSON is InvitationSerializer: id, sender, recipient ({id, display_name, tag}), created_at, expires_at.
func invitationJSON(cfg core.Config, i *invitation) map[string]any {
	return map[string]any{
		"id": i.ID, "sender": i.Sender.json(), "recipient": i.Recipient.json(),
		"created_at": cfg.DateTime(i.CreatedAt), "expires_at": cfg.DateTime(i.ExpiresAt),
	}
}

// pending is services.pending_invitations (not accepted, not declined, not expired), newest first (the
// model's default ordering), with an extra condition on alias i.
func pending(ctx context.Context, db core.Querier, where string, args ...any) ([]*invitation, error) {
	args = append([]any{time.Now()}, args...)
	rows, err := db.Query(ctx, `SELECT i.id, i.created_at, i.expires_at, s.id, s.display_name, s.tag, r.id, r.display_name, r.tag
		FROM couple_invitations_invitation i JOIN users_user s ON s.id = i.sender_id JOIN users_user r ON r.id = i.recipient_id
		WHERE i.accepted_at IS NULL AND i.declined_at IS NULL AND i.expires_at > $1 AND `+where+`
		ORDER BY i.created_at DESC, i.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*invitation
	for rows.Next() {
		i := &invitation{}
		if err := rows.Scan(&i.ID, &i.CreatedAt, &i.ExpiresAt, &i.Sender.ID, &i.Sender.DisplayName, &i.Sender.Tag,
			&i.Recipient.ID, &i.Recipient.DisplayName, &i.Recipient.Tag); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func listJSON(cfg core.Config, items []*invitation) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, i := range items {
		out = append(out, invitationJSON(cfg, i))
	}
	return out
}

// ListJSON is the GET /api/couple-invitations/ body: {"received": [...], "sent": [...]} (also used by
// GET /api/bootstrap/).
func ListJSON(c *core.Ctx) (map[string]any, error) {
	received, err := pending(c.Context(), c.DB, "i.recipient_id = $2", c.User.ID)
	if err != nil {
		return nil, err
	}
	sent, err := pending(c.Context(), c.DB, "i.sender_id = $2", c.User.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"received": listJSON(c.Cfg, received), "sent": listJSON(c.Cfg, sent)}, nil
}

func list(c *core.Ctx) error {
	body, err := ListJSON(c)
	if err != nil {
		return err
	}
	return c.JSON(200, body)
}

func paired(ctx context.Context, db core.Querier, ids ...int64) (bool, error) {
	var exists bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM couples_membership WHERE user_id = ANY($1))`, ids).Scan(&exists)
	return exists, err
}

// create is services.create_invitation: invite the user with this tag ('#A7K2M9QX', also accepted without
// '#' and in lowercase); inviting the same person again returns the pending invitation.
func create(c *core.Ctx) error {
	data, err := c.Data()
	if err != nil {
		return err
	}
	f := core.NewForm(data, false)
	tag, _ := users.CharField(f, "tag", true, false, 9)
	if err := f.Err(); err != nil {
		return err
	}
	ctx := c.Context()
	var recipient person
	err = c.DB.QueryRow(ctx, `SELECT id, display_name, tag FROM users_user WHERE tag = $1 LIMIT 1`, users.NormalizeTag(tag)).
		Scan(&recipient.ID, &recipient.DisplayName, &recipient.Tag)
	if core.NoRows(err) {
		return core.Invalid("Không tìm thấy người dùng với mã này.")
	}
	if err != nil {
		return err
	}
	if recipient.ID == c.User.ID {
		return core.Invalid("Bạn không thể ghép đôi với chính mình.")
	}
	if taken, err := paired(ctx, c.DB, c.User.ID, recipient.ID); err != nil {
		return err
	} else if taken {
		return core.Invalid("Một trong hai người đã ghép đôi.")
	}
	existing, err := pending(ctx, c.DB, "i.sender_id = $2 AND i.recipient_id = $3", c.User.ID, recipient.ID)
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return c.JSON(201, invitationJSON(c.Cfg, existing[0]))
	}
	now := time.Now().Truncate(time.Microsecond)
	inv := &invitation{CreatedAt: now, ExpiresAt: now.Add(expiry),
		Sender: person{ID: c.User.ID, DisplayName: c.User.DisplayName, Tag: c.User.Tag}, Recipient: recipient}
	err = c.DB.QueryRow(ctx, `INSERT INTO couple_invitations_invitation (created_at, expires_at, accepted_at, declined_at, sender_id, recipient_id)
		VALUES ($1, $2, NULL, NULL, $3, $4) RETURNING id`, inv.CreatedAt, inv.ExpiresAt, c.User.ID, recipient.ID).Scan(&inv.ID)
	if err != nil {
		return err
	}
	return c.JSON(201, invitationJSON(c.Cfg, inv))
}

// lockedPending is services.locked_pending_invitation: the invitation addressed to this user, row-locked;
// 404 if there is none, 400 if it was answered or has expired. Returns the sender's id.
func lockedPending(ctx context.Context, tx pgx.Tx, userID, id int64) (int64, error) {
	var senderID int64
	var acceptedAt, declinedAt *time.Time
	var expiresAt time.Time
	err := tx.QueryRow(ctx, `SELECT sender_id, accepted_at, declined_at, expires_at FROM couple_invitations_invitation
		WHERE id = $1 AND recipient_id = $2 ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, id, userID).Scan(&senderID, &acceptedAt, &declinedAt, &expiresAt)
	if core.NoRows(err) {
		return 0, core.NotFound("Không tìm thấy lời mời.")
	}
	if err != nil {
		return 0, err
	}
	if acceptedAt != nil || declinedAt != nil || !expiresAt.After(time.Now()) {
		return 0, core.Invalid("Lời mời không hợp lệ hoặc đã hết hạn.")
	}
	return senderID, nil
}

// accept is services.accept_invitation: in one transaction, with the invitation and both users locked, make
// the couple, both memberships and this year's cabinet ('Tủ thương').
func accept(c *core.Ctx) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	ctx := c.Context()
	var coupleID int64
	err = core.InTx(ctx, c.DB, func(tx pgx.Tx) error {
		senderID, err := lockedPending(ctx, tx, c.User.ID, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM users_user WHERE id = ANY($1) ORDER BY id FOR UPDATE`, []int64{c.User.ID, senderID}); err != nil {
			return err
		}
		if taken, err := paired(ctx, tx, c.User.ID, senderID); err != nil {
			return err
		} else if taken {
			return core.Invalid("Một trong hai người đã ghép đôi.")
		}
		now := time.Now().Truncate(time.Microsecond)
		// Couple's model defaults (Django sets them in Python; the columns have no DEFAULT)
		err = tx.QueryRow(ctx, `INSERT INTO couples_couple (created_at, name, met_on, dating_since, pet_name, pet_type, pet_mood,
			points_earned, points_spent, quiz_streak_day, quiz_streak_run, quiz_streak_best)
			VALUES ($1, 'Tủ thương của chúng ta', NULL, NULL, 'Bờm', 'dog', '', 0, 0, NULL, 0, 0) RETURNING id`, now).Scan(&coupleID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO couples_membership (user_id, couple_id) VALUES ($1, $3), ($2, $3)`, c.User.ID, senderID, coupleID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO cabinets_cabinet (created_at, couple_id, name, year) VALUES ($1, $2, 'Tủ thương', $3)`,
			now, coupleID, c.Cfg.Today().Year()); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE couple_invitations_invitation SET accepted_at = $2 WHERE id = $1`, id, now)
		return err
	})
	if err != nil {
		return err
	}
	c.ForgetCouple()
	return c.JSON(200, map[string]any{"couple_id": coupleID})
}

// decline is services.decline_invitation.
func decline(c *core.Ctx) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	ctx := c.Context()
	err = core.InTx(ctx, c.DB, func(tx pgx.Tx) error {
		if _, err := lockedPending(ctx, tx, c.User.ID, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE couple_invitations_invitation SET declined_at = $2 WHERE id = $1`, id, time.Now().Truncate(time.Microsecond))
		return err
	})
	if err != nil {
		return err
	}
	return c.NoContent()
}
