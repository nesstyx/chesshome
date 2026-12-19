// db.go — пул соединений PostgreSQL.
// До миграции зависимость pgx была убрана как мёртвый код (рейтинг-сервис к БД
// не обращался). С переездом REST-доменов в Go БД снова нужна; возвращаем
// github.com/jackc/pgx/v5 через stdlib-адаптер database/sql — тот же драйвер,
// что стоял в проекте раньше, чистый Go без cgo.
package platform

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

var DB *sql.DB

// ConnectDB открывает пул с теми же параметрами, что server/db.js:
// max 30, idle 30с, таймаут на получение соединения 5с.
func ConnectDB(databaseURL string) error {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(30)
	db.SetMaxIdleConns(30)
	db.SetConnMaxIdleTime(30 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("postgres недоступен: %w", err)
	}
	DB = db
	return nil
}

// QueryRow/Query/Exec — тонкие обёртки, чтобы хендлеры не тянули database/sql
// туда-сюда и ошибки переподключения ловились в одном месте.
func QueryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return DB.QueryRowContext(ctx, query, args...)
}

func Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return DB.QueryContext(ctx, query, args...)
}

func Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return DB.ExecContext(ctx, query, args...)
}

// WithTransaction — аналог withTransaction из server/db.js: одно соединение
// на весь колбэк, при ошибке автоматический ROLLBACK. defer покрывает и
// панику в callback (раньше транзакция оставалась открытой).
func WithTransaction(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op после успешного Commit (sql.ErrTxDone)
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
