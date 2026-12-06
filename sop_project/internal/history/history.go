package history

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"resource-importer/internal/catalog"
)

type Student struct {
	ID     int64  `json:"id"`
	Cohort string `json:"cohort,omitempty"`
}

type Account struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type Message struct {
	ID       int64      `json:"id"`
	AuthorID int64      `json:"author_id"`
	Author   string     `json:"author"`
	Channel  string     `json:"channel"`
	Topic    string     `json:"topic"`
	Text     string     `json:"text"`
	URL      string     `json:"url"`
	SentAt   time.Time  `json:"sent_at"`
	EditedAt *time.Time `json:"edited_at,omitempty"`
}

type SheetRecord struct {
	BookID      string              `json:"spreadsheet_id"`
	BookTitle   string              `json:"spreadsheet_title"`
	SheetID     int                 `json:"sheet_id"`
	SheetTitle  string              `json:"sheet_title"`
	Row         int                 `json:"row,omitempty"`
	Description string              `json:"description,omitempty"`
	Attributes  json.RawMessage     `json:"attributes,omitempty"`
	Headers     []catalog.SheetCell `json:"headers,omitempty"`
	Cells       []catalog.SheetCell `json:"cells,omitempty"`
	Status      string              `json:"status"`
}

type History struct {
	Student  Student       `json:"student"`
	Accounts []Account     `json:"zulip_accounts"`
	Messages []Message     `json:"messages"`
	Records  []SheetRecord `json:"sheet_records"`
}

type SheetMatch struct {
	Column    int    `json:"column"`
	Value     string `json:"value"`
	HeaderRow int    `json:"header_row"`
}

type sheetAttributes struct {
	Match *SheetMatch `json:"student_identity,omitempty"`
}

func CreateStudent(ctx context.Context, db *sql.DB, cohort string) (int64, error) {
	var id int64
	err := db.QueryRowContext(ctx, `
		INSERT INTO integration.students (cohort_code) VALUES (NULLIF($1, '')) RETURNING student_id
	`, strings.TrimSpace(cohort)).Scan(&id)
	return id, err
}

func LinkZulip(ctx context.Context, db *sql.DB, studentID, userID int64) error {
	return linkZulip(ctx, db, studentID, userID, "manual")
}

type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func linkZulip(ctx context.Context, db sqlExecutor, studentID, userID int64, method string) error {
	result, err := db.ExecContext(ctx, `
		INSERT INTO integration.zulip_student_links (zulip_user_id, student_id, match_method, verified_at)
		VALUES ($1, $2, $3, CURRENT_TIMESTAMP)
		ON CONFLICT (zulip_user_id) DO UPDATE SET verified_at = CURRENT_TIMESTAMP
		WHERE zulip_student_links.student_id = EXCLUDED.student_id
	`, userID, studentID, method)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return fmt.Errorf("Zulip account %d already belongs to another student", userID)
	}
	return nil
}

func LinkSheet(ctx context.Context, db *sql.DB, studentID int64, bookID string, sheetID int, match SheetMatch) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	sheet, err := lockSheet(ctx, tx, bookID, sheetID)
	if err != nil {
		return 0, err
	}
	row, err := sheet.link(ctx, tx, studentID, match, "manual_identity")
	if err != nil {
		return 0, err
	}
	return row, tx.Commit()
}

type sheetKey struct {
	book string
	id   int
}

type lockedSheet struct {
	key      sheetKey
	rowCount int
	matches  sheetMatcher
	byKey    map[string][]int64
	byRow    map[int][]sheetClaim
	rowByKey map[string]int
}

type sheetClaim struct {
	key     string
	student int64
}

func lockSheet(ctx context.Context, tx *sql.Tx, bookID string, sheetID int) (*lockedSheet, error) {
	sheet := &lockedSheet{
		key:      sheetKey{bookID, sheetID},
		byKey:    make(map[string][]int64),
		byRow:    make(map[int][]sheetClaim),
		rowByKey: make(map[string]int),
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `
		SELECT cells, row_count FROM public.sheet_snapshots
		WHERE spreadsheet_id = $1 AND sheet_id = $2 FOR NO KEY UPDATE
	`, bookID, sheetID).Scan(&raw, &sheet.rowCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("sheet %s/%d was not imported", bookID, sheetID)
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &sheet.matches.cells); err != nil {
		return nil, fmt.Errorf("decode sheet cells: %w", err)
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT l.student_id, r.source_key, COALESCE(r.source_row, 0), r.attributes->'student_identity'
		FROM integration.student_sheet_links AS l
		JOIN integration.sheet_records AS r ON r.record_id = l.record_id
		WHERE r.spreadsheet_id = $1 AND r.sheet_id = $2 AND l.match_status = 'confirmed'
	`, bookID, sheetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var claim sheetClaim
		var row int
		var identity []byte
		if err := rows.Scan(&claim.student, &claim.key, &row, &identity); err != nil {
			return nil, err
		}
		sheet.byKey[claim.key] = append(sheet.byKey[claim.key], claim.student)
		if len(identity) > 0 {
			match, err := decodeSheetMatch(identity)
			if err != nil {
				return nil, err
			}
			row, err = sheet.matches.find(match)
			if errors.Is(err, errRowMissing) || errors.Is(err, errRowAmbiguous) {
				continue
			}
			if err != nil {
				return nil, err
			}
		}
		sheet.byRow[row] = append(sheet.byRow[row], claim)
		sheet.rowByKey[claim.key] = row
	}
	return sheet, rows.Err()
}

func (s *lockedSheet) link(ctx context.Context, tx *sql.Tx, studentID int64, match SheetMatch, method string) (int, error) {
	match.Value = strings.TrimSpace(match.Value)
	if match.Value == "" || match.Column <= 0 || match.HeaderRow < 0 {
		return 0, fmt.Errorf("invalid sheet identity")
	}
	if match.HeaderRow > s.rowCount {
		return 0, fmt.Errorf("header row exceeds sheet height")
	}
	row, err := s.matches.find(match)
	if err != nil {
		return 0, fmt.Errorf("sheet %s/%d: %w", s.key.book, s.key.id, err)
	}

	key := fmt.Sprintf("identity:%d:%x", match.Column, sha256.Sum256([]byte(match.Value)))
	for _, owner := range s.byKey[key] {
		if owner != studentID {
			return 0, fmt.Errorf("sheet identity is already confirmed for another student")
		}
	}
	for _, claim := range s.byRow[row] {
		if claim.key == key {
			continue
		}
		if claim.student != studentID {
			return 0, fmt.Errorf("sheet row %d is already confirmed for another student", row)
		}
		return 0, fmt.Errorf("sheet row %d is already confirmed with a different identifier", row)
	}

	attributes, err := json.Marshal(sheetAttributes{Match: &match})
	if err != nil {
		return 0, err
	}
	var recordID int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO integration.sheet_records
			(spreadsheet_id, sheet_id, source_key, source_row, source_column, attributes)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (spreadsheet_id, sheet_id, source_key) DO UPDATE
		SET source_row = EXCLUDED.source_row, attributes = EXCLUDED.attributes, updated_at = CURRENT_TIMESTAMP
		RETURNING record_id
	`, s.key.book, s.key.id, key, row, match.Column, attributes).Scan(&recordID)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO integration.student_sheet_links (student_id, record_id, match_status, match_method, verified_at)
		VALUES ($1, $2, 'confirmed', $3, CURRENT_TIMESTAMP)
		ON CONFLICT (student_id, record_id) DO UPDATE
		SET match_status = 'confirmed',
		    match_method = CASE WHEN student_sheet_links.match_status = 'confirmed'
		                        THEN student_sheet_links.match_method ELSE EXCLUDED.match_method END,
		    verified_at = CURRENT_TIMESTAMP
	`, studentID, recordID, method)
	if err != nil {
		return 0, err
	}

	// The same identity can be reconfirmed with a different header boundary.
	// Keep its current position consistent for subsequent links in this transaction.
	if previous, ok := s.rowByKey[key]; ok {
		claims := s.byRow[previous]
		for i, claim := range claims {
			if claim.key == key {
				s.byRow[previous] = append(claims[:i], claims[i+1:]...)
				break
			}
		}
	}
	s.byKey[key] = []int64{studentID}
	s.byRow[row] = append(s.byRow[row], sheetClaim{key, studentID})
	s.rowByKey[key] = row
	return row, nil
}

func decodeSheetMatch(identity []byte) (SheetMatch, error) {
	var match SheetMatch
	if err := json.Unmarshal(identity, &match); err != nil {
		return match, fmt.Errorf("decode saved sheet identity: %w", err)
	}
	if match.Column <= 0 || match.Value == "" || match.HeaderRow < 0 {
		return match, fmt.Errorf("invalid saved sheet identity")
	}
	return match, nil
}

var (
	errRowMissing   = errors.New("identity not found in sheet")
	errRowAmbiguous = errors.New("identity matches multiple rows in sheet")
)

func locateSheetRow(raw []byte, match SheetMatch) (int, []catalog.SheetCell, error) {
	var cells []catalog.SheetCell
	if err := json.Unmarshal(raw, &cells); err != nil {
		return 0, nil, fmt.Errorf("decode sheet cells: %w", err)
	}
	row, err := findSheetRow(cells, match)
	return row, cells, err
}

type sheetMatcher struct {
	cells   []catalog.SheetCell
	columns map[int]map[string][]int
}

func findSheetRow(cells []catalog.SheetCell, match SheetMatch) (int, error) {
	matcher := sheetMatcher{cells: cells}
	return matcher.find(match)
}

func (s *sheetMatcher) find(match SheetMatch) (int, error) {
	values, err := s.column(match.Column)
	if err != nil {
		return 0, err
	}
	var row int
	for _, current := range values[match.Value] {
		if current <= match.HeaderRow {
			continue
		}
		if row != 0 && current != row {
			return 0, errRowAmbiguous
		}
		row = current
	}
	if row == 0 {
		return 0, errRowMissing
	}
	return row, nil
}

func (s *sheetMatcher) column(column int) (map[string][]int, error) {
	if values, ok := s.columns[column]; ok {
		return values, nil
	}
	values := make(map[string][]int)
	for _, cell := range s.cells {
		if cell.Column != column {
			continue
		}
		var data struct {
			Formatted *string `json:"formattedValue"`
			Effective struct {
				String *string     `json:"stringValue"`
				Number json.Number `json:"numberValue"`
			} `json:"effectiveValue"`
		}
		if err := json.Unmarshal(cell.Data, &data); err != nil {
			return nil, fmt.Errorf("decode identity cell: %w", err)
		}
		value := data.Effective.Number.String()
		if data.Effective.String != nil {
			value = *data.Effective.String
		}
		if data.Formatted != nil {
			value = *data.Formatted
		}
		if value = strings.TrimSpace(value); value != "" {
			values[value] = append(values[value], cell.Row)
		}
	}
	if s.columns == nil {
		s.columns = make(map[int]map[string][]int)
	}
	s.columns[column] = values
	return values, nil
}
