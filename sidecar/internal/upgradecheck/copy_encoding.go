package upgradecheck

import (
	"context"
	"errors"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

var errCatalogEncoding = errors.New("cannot represent catalog text in the report")

// MULE_INTERNAL cannot negotiate UTF8 at startup. Let the server open the
// selected database, then pin the conversion before reading any catalog.
func setCopyEncoding(ctx context.Context, tx pgx.Tx) error {
	conn := tx.Conn().PgConn()
	server := conn.ParameterStatus("server_encoding")
	want, sql := "UTF8", Tag+"SET LOCAL client_encoding = 'UTF8'"
	switch server {
	case "":
		return errCatalogEncoding
	case "MULE_INTERNAL":
		want, sql = server, Tag+"SET LOCAL client_encoding = 'MULE_INTERNAL'"
	case "SQL_ASCII":
		want, sql = server, Tag+"SET LOCAL client_encoding = 'SQL_ASCII'"
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		return err
	}
	if conn.ParameterStatus("client_encoding") != want {
		return errCatalogEncoding
	}
	return nil
}

// pgx scans text into Go strings byte for byte. A raw identifier can be
// well-formed UTF8 by coincidence. Accept non-ASCII only with known UTF8 output.
func catalogTextOK(tx pgx.Tx, values ...string) bool {
	for _, value := range values {
		for i := 0; i < len(value); i++ {
			if value[i] < utf8.RuneSelf {
				continue
			}
			conn := tx.Conn().PgConn()
			switch conn.ParameterStatus("server_encoding") {
			case "", "MULE_INTERNAL", "SQL_ASCII":
				return false
			}
			if conn.ParameterStatus("client_encoding") != "UTF8" || !utf8.ValidString(value) {
				return false
			}
			break
		}
	}
	return true
}
