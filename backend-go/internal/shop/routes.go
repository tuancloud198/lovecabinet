// Package shop ports backend/shop (see backend-go/PORTING.md).
//
// Prices are in pet points; buying spends shop points only (pet growth keeps every point earned). Items live
// in shop_shopitem: 'theme_<name>' (a look) or 'pet_<Couple.pet_type>'. Inactive items aren't sold any more,
// but couples who bought one keep it.
package shop

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"lovecabinet/api/internal/core"
)

// Register adds this module's endpoints.
func Register(app *core.App, mux *http.ServeMux) {
	app.Route(mux, "/api/shop/{$}", core.Authenticated, map[string]core.Handler{"GET": state})
	app.Route(mux, "/api/shop/{item}/buy/{$}", core.Authenticated, map[string]core.Handler{"POST": buy})
}

// StateJSON is the shop/ body: the couple's points (earned / spent / balance, stored on the couple) and the
// items on sale plus any the couple bought that aren't sold any more, with what's owned.
func StateJSON(c *core.Ctx, couple *core.Couple) (map[string]any, error) {
	ctx := c.Context()
	rows, err := c.DB.Query(ctx, `SELECT item FROM shop_purchase WHERE couple_id = $1`, couple.ID)
	if err != nil {
		return nil, err
	}
	owned := map[string]bool{}
	keys := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return nil, err
		}
		owned[key] = true
		keys = append(keys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = c.DB.Query(ctx, `SELECT key, kind, name, description, price FROM shop_shopitem
		WHERE active OR key = ANY($1) ORDER BY position ASC, key ASC`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var key, kind, name, description string
		var price int64
		if err := rows.Scan(&key, &kind, &name, &description, &price); err != nil {
			return nil, err
		}
		items = append(items, map[string]any{"id": key, "kind": kind, "name": name, "description": description, "price": price, "owned": owned[key]})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"earned": couple.PointsEarned, "spent": couple.PointsSpent, "balance": couple.Balance(), "items": items}, nil
}

// state is GET /api/shop/.
func state(c *core.Ctx) error {
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	data, err := StateJSON(c, couple)
	if err != nil {
		return err
	}
	return c.JSON(200, data)
}

// buy is POST /api/shop/{item}/buy/ (shop.services.buy): each item once per couple (shared by both
// partners), paid from the balance; 201 with the new shop state.
func buy(c *core.Ctx) error {
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	ctx := c.Context()
	key := c.R.PathValue("item")
	var price int64
	err = c.DB.QueryRow(ctx, `SELECT price FROM shop_shopitem WHERE key = $1 AND active`, key).Scan(&price)
	if core.NoRows(err) {
		return core.NotFound("Không có món này trong cửa hàng.")
	}
	if err != nil {
		return err
	}
	err = core.InTx(ctx, c.DB, func(tx pgx.Tx) error {
		var earned, spent int64 // one purchase at a time per couple
		if err := tx.QueryRow(ctx, `SELECT points_earned, points_spent FROM couples_couple WHERE id = $1 FOR UPDATE`, couple.ID).Scan(&earned, &spent); err != nil {
			return err
		}
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM shop_purchase WHERE couple_id = $1 AND item = $2)`, couple.ID, key).Scan(&owned); err != nil {
			return err
		}
		if owned {
			return core.Invalid("Hai bạn đã có món này rồi.")
		}
		if balance(earned, spent) < price {
			return core.Invalid("Chưa đủ điểm để mua món này.")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO shop_purchase (created_at, couple_id, buyer_id, item, price) VALUES ($1, $2, $3, $4, $5)`,
			time.Now(), couple.ID, c.User.ID, key, price); err != nil {
			if core.IsUniqueViolation(err, "") {
				return core.Invalid("Hai bạn đã có món này rồi.")
			}
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE couples_couple SET points_spent = points_spent + $2 WHERE id = $1`, couple.ID, price)
		return err
	})
	if err != nil {
		return err
	}
	// couple.refresh_from_db(): the shop state (and the rest of this request) sees the new points.
	c.ForgetCouple()
	if couple, err = c.CoupleFor(); err != nil {
		return err
	}
	data, err := StateJSON(c, couple)
	if err != nil {
		return err
	}
	return c.JSON(201, data)
}

// balance is Couple.points_balance: earned - spent, never below 0.
func balance(earned, spent int64) int64 {
	if earned < spent {
		return 0
	}
	return earned - spent
}
