// Package migrations применяет *.up.sql по порядку. *.down.sql - откат вручную через psql.
package migrations

import (
	"embed"
	"io/fs"
	"log"
	"strings"

	"taskup/internal/pg"
)

//go:embed *.up.sql
var files embed.FS

// Up выполняет ещё не применённые миграции. Блокировка не даёт двум копиям ядра
// мигрировать одновременно; каждая миграция идёт в своей транзакции.
func Up(db *pg.DB) error {
	return db.With(func(c *pg.Conn) error {
		if err := c.Exec(`SELECT pg_advisory_lock(727001)`); err != nil {
			return err
		}
		defer c.Exec(`SELECT pg_advisory_unlock(727001)`)
		if err := c.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		names, err := fs.Glob(files, "*.up.sql") // список отсортирован
		if err != nil {
			return err
		}
		for _, name := range names {
			version := strings.TrimSuffix(name, ".up.sql")
			rows, err := c.Query(`SELECT 1 FROM schema_migrations WHERE version=$1`, version)
			if err != nil {
				return err
			}
			if len(rows) > 0 {
				continue
			}
			sql, err := files.ReadFile(name)
			if err != nil {
				return err
			}
			err = c.Tx("BEGIN", func() error {
				if err := c.Exec(string(sql)); err != nil {
					return err
				}
				_, err := c.Query(`INSERT INTO schema_migrations (version) VALUES ($1)`, version)
				return err
			})
			if err != nil {
				return err
			}
			log.Println("миграция применена:", version)
		}
		return nil
	})
}
