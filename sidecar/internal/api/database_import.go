package api

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/pg-sage/sidecar/internal/store"
)

// csvImportResult is the response for CSV bulk import.
type csvImportResult struct {
	Phase    string           `json:"phase,omitempty"`
	Imported int              `json:"imported"`
	Skipped  int              `json:"skipped"`
	Errors   []csvImportError `json:"errors"`
}

type csvImportError struct {
	Row   int    `json:"row"`
	Error string `json:"error"`
}

// processCSVImport reads a CSV file and creates database records.
// CSV columns: name,host,port,database_name,username,password,sslmode
func processCSVImport(
	ctx context.Context,
	ds *store.DatabaseStore,
	file io.Reader,
	createdBy int, deps ...*DatabaseDeps,
) csvImportResult {
	result := csvImportResult{
		Errors: []csvImportError{},
	}
	reader := csv.NewReader(file)

	if msg := readCSVHeader(reader); msg != "" {
		result.Errors = append(result.Errors, csvImportError{Row: 1, Error: msg})
		return result
	}
	count, _ := ds.Count(ctx)
	row := 1
	for {
		row++
		record, readErr := reader.Read()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			result.Errors = append(result.Errors,
				csvImportError{
					Row:   row,
					Error: fmt.Sprintf("parse error: %v", readErr),
				})
			continue
		}
		importErr := importOneRow(
			ctx, ds, record, row, createdBy, &count, deps...)
		if importErr != nil {
			result.Errors = append(result.Errors, *importErr)
			continue
		}
		result.Imported++
	}
	result.Skipped = len(result.Errors)
	return result
}

func importOneRow(
	ctx context.Context,
	ds *store.DatabaseStore,
	record []string,
	row, createdBy int,
	count *int, deps ...*DatabaseDeps,
) *csvImportError {
	if len(record) < 7 {
		return &csvImportError{
			Row:   row,
			Error: "not enough columns (need 7)",
		}
	}
	if *count >= 50 {
		return &csvImportError{
			Row:   row,
			Error: "maximum of 50 databases reached",
		}
	}
	port, err := strconv.Atoi(record[2])
	if err != nil {
		return &csvImportError{
			Row:   row,
			Error: fmt.Sprintf("invalid port: %s", record[2]),
		}
	}
	input := store.DatabaseInput{
		Name:          record[0],
		Host:          record[1],
		Port:          port,
		DatabaseName:  record[3],
		Username:      record[4],
		Password:      record[5],
		SSLMode:       record[6],
		TrustLevel:    "observation",
		ExecutionMode: "approval",
	}
	if len(deps) > 0 && deps[0].PrepareInBackground && deps[0].ApplyCreate != nil {
		_, err = deps[0].ApplyCreate(ctx, input, createdBy)
	} else {
		_, err = ds.Create(ctx, input, createdBy)
	}
	if err != nil {
		return csvCreateFailure(row, err)
	}
	*count++
	return nil
}

func validCSVHeader(header []string) bool {
	expected := []string{
		"name", "host", "port", "database_name",
		"username", "password", "sslmode",
	}
	if len(header) < len(expected) {
		return false
	}
	for i, col := range expected {
		if header[i] != col {
			return false
		}
	}
	return true
}

func importCSVHandler(
	deps *DatabaseDeps,
) http.HandlerFunc {
	const maxUpload = 5 << 20 // 5 MB total upload limit
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			deny(w, "invalid multipart form",
				http.StatusBadRequest)
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			deny(w, "missing file field",
				http.StatusBadRequest)
			return
		}
		defer func() { _ = file.Close() }()

		user := UserFromContext(r.Context())
		createdBy := 0
		if user != nil {
			createdBy = user.ID
		}
		result := processCSVImport(
			r.Context(), deps.Store, file, createdBy, deps)
		if deps.PrepareInBackground && result.Imported > 0 {
			result.Phase = "preparing"
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
		}
		jsonResponse(w, result)
	}
}

func readCSVHeader(reader *csv.Reader) string {
	header, err := reader.Read()
	if err != nil {
		return "failed to read CSV header"
	}
	return csvHeaderProblem(header)
}

func csvCreateFailure(row int, err error) *csvImportError {
	msg := err.Error()
	var failed previewError
	if !errors.As(err, &failed) && !errors.Is(err, store.ErrValidation) &&
		!errors.Is(err, ErrDatabaseConnection) && !errors.Is(err, ErrDatabasePassword) {
		// Internal failure (DB / encryption / marshal).
		// Log the real error and return a generic row-level
		// message so we don't leak PG or crypto internals via
		// the import response.
		slog.Error("csv import row create failed",
			"row", row, "err", err)
		msg = "internal error creating row"
	}
	return &csvImportError{
		Row:   row,
		Error: msg,
	}
}
