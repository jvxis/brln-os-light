package server

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

var errPostgresUnavailable = errors.New("application database temporarily unavailable")

func postgresRestartError(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "57P01" || pg.Code == "57P02" || pg.Code == "57P03"
	}
	var op *net.OpError
	return errors.As(err, &op) || errors.Is(err, context.DeadlineExceeded)
}

func ResolveNotificationsDSN(logger *log.Logger) (string, error) {
	// A restart is not evidence of a stale password. Do not rotate the
	// application role while existing pools still use its credentials.
	current := strings.TrimSpace(os.Getenv("NOTIFICATIONS_PG_DSN"))
	if current != "" && !isPlaceholderDSN(current) {
		err := probeNotificationsDSN(current)
		if err == nil {
			return current, nil
		}
		if postgresRestartError(err) {
			return "", errPostgresUnavailable
		}
	}
	return resolveNotificationsDSN(
		"",
		postgresNotificationsDSNUsable,
		func() (string, error) { return bootstrapNotificationsDSN(logger) },
	)
}

func resolveNotificationsDSN(current string, usable func(string) bool, bootstrap func() (string, error)) (string, error) {
	current = strings.TrimSpace(current)
	if current != "" && !isPlaceholderDSN(current) && usable != nil && usable(current) {
		return current, nil
	}
	if bootstrap == nil {
		return "", errors.New("NOTIFICATIONS_PG_DSN not set")
	}
	dsn, err := bootstrap()
	if err != nil {
		return "", err
	}
	dsn = strings.TrimSpace(dsn)
	if dsn == "" || isPlaceholderDSN(dsn) || usable == nil || !usable(dsn) {
		return "", errors.New("NOTIFICATIONS_PG_DSN is unavailable")
	}
	return dsn, nil
}
