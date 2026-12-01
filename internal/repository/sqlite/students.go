package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Goodmoder-ux/collect-bot/internal/domain"
	sqlitedriver "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type StudentRepository struct{ db *sql.DB }

func NewStudentRepository(db *sql.DB) *StudentRepository { return &StudentRepository{db: db} }

var _ domain.StudentRepository = (*StudentRepository)(nil)

const studentColumns = `id, telegram_id, full_name, role, created_at, archived_at`

func (r *StudentRepository) GetByID(ctx context.Context, id int64) (domain.Student, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+studentColumns+` FROM students WHERE id = ?`, id)
	student, err := scanStudent(row)
	if err != nil {
		return domain.Student{}, fmt.Errorf("get student %d: %w", id, err)
	}
	return student, nil
}

// GetByTelegramID returns the student linked to telegramID.
func (r *StudentRepository) GetByTelegramID(ctx context.Context, telegramID int64) (domain.Student, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+studentColumns+`
		FROM students WHERE telegram_id = ?`, telegramID)
	student, err := scanStudent(row)
	if err != nil {
		return domain.Student{}, fmt.Errorf("get student by Telegram ID %d: %w", telegramID, err)
	}
	return student, nil
}

func (r *StudentRepository) SetTelegramID(ctx context.Context, studentID, telegramID int64) error {
	result, err := r.db.ExecContext(ctx, `UPDATE students SET telegram_id = ?
		WHERE id = ? AND telegram_id IS NULL AND archived_at IS NULL`,
		telegramID, studentID)
	if err != nil {
		return fmt.Errorf("link student %d to Telegram ID %d: %w", studentID, telegramID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check student %d link: %w", studentID, err)
	}
	if affected != 1 {
		return fmt.Errorf("student %d is already linked or does not exist", studentID)
	}
	return nil
}

func (r *StudentRepository) CreatePendingRegistration(ctx context.Context, telegramID, studentID int64, username string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin pending registration for Telegram ID %d: %w", telegramID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM pending_registrations WHERE student_id = ?`, studentID); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("replace pending registration for student %d: %w", studentID, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO pending_registrations(telegram_id, student_id, username)
		VALUES (?, ?, ?)
		ON CONFLICT(telegram_id) DO UPDATE SET student_id = excluded.student_id,
		username = excluded.username, requested_at = CURRENT_TIMESTAMP`,
		telegramID, studentID, nullableString(username)); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("create pending registration for Telegram ID %d: %w", telegramID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit pending registration for Telegram ID %d: %w", telegramID, err)
	}
	return nil
}

func (r *StudentRepository) GetPendingRegistrationByStudentID(ctx context.Context, studentID int64) (domain.PendingRegistration, error) {
	var pending domain.PendingRegistration
	var username sql.NullString
	var requestedAt sqliteTime
	err := r.db.QueryRowContext(ctx, `SELECT id, telegram_id, student_id, username, requested_at
		FROM pending_registrations WHERE student_id = ?`, studentID).
		Scan(&pending.ID, &pending.TelegramID, &pending.StudentID, &username, &requestedAt)
	if err != nil {
		return domain.PendingRegistration{}, fmt.Errorf("get pending registration for student %d: %w", studentID, err)
	}
	pending.Username = username.String
	pending.RequestedAt = requestedAt.Time
	return pending, nil
}

func (r *StudentRepository) DeletePendingRegistration(ctx context.Context, studentID int64) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM pending_registrations WHERE student_id = ?`, studentID); err != nil {
		return fmt.Errorf("delete pending registration for student %d: %w", studentID, err)
	}
	return nil
}

func (r *StudentRepository) ListUnregistered(ctx context.Context) ([]domain.Student, error) {
	return r.list(ctx, `WHERE telegram_id IS NULL AND archived_at IS NULL`)
}

func (r *StudentRepository) ListRegistered(ctx context.Context) ([]domain.Student, error) {
	return r.list(ctx, `WHERE telegram_id IS NOT NULL AND archived_at IS NULL`)
}

func (r *StudentRepository) Search(ctx context.Context, query string) ([]domain.Student, error) {
	pattern := "%" + strings.TrimSpace(query) + "%"
	rows, err := r.db.QueryContext(ctx, `SELECT `+studentColumns+`
		FROM students WHERE full_name LIKE ? OR CAST(telegram_id AS TEXT) LIKE ?
		ORDER BY archived_at IS NOT NULL, full_name`, pattern, pattern)
	if err != nil {
		return nil, fmt.Errorf("search students: %w", err)
	}
	defer rows.Close()
	var result []domain.Student
	for rows.Next() {
		student, err := scanStudent(rows)
		if err != nil {
			return nil, fmt.Errorf("scan searched student: %w", err)
		}
		result = append(result, student)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate searched students: %w", err)
	}
	return result, nil
}

func (r *StudentRepository) UnlinkTelegramID(ctx context.Context, studentID int64) error {
	result, err := r.db.ExecContext(ctx, `UPDATE students SET telegram_id = NULL WHERE id = ?`, studentID)
	if err != nil {
		return fmt.Errorf("unlink student %d: %w", studentID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check unlink student %d: %w", studentID, err)
	}
	if affected != 1 {
		return fmt.Errorf("unlink student %d: %w", studentID, sql.ErrNoRows)
	}
	return nil
}

// list is only called with constant WHERE clauses, never with user input.
func (r *StudentRepository) list(ctx context.Context, condition string) ([]domain.Student, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+studentColumns+` FROM students `+condition+` ORDER BY id`) //nolint:gosec // constant condition
	if err != nil {
		return nil, fmt.Errorf("list students: %w", err)
	}
	defer rows.Close()
	var result []domain.Student
	for rows.Next() {
		student, err := scanStudent(rows)
		if err != nil {
			return nil, fmt.Errorf("scan student: %w", err)
		}
		result = append(result, student)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate students: %w", err)
	}
	return result, nil
}

type rowScanner interface{ Scan(...any) error }

func scanStudent(row rowScanner) (domain.Student, error) {
	var student domain.Student
	var telegramID sql.NullInt64
	var createdAt, archivedAt sqliteTime
	if err := row.Scan(&student.ID, &telegramID, &student.FullName, &student.Role, &createdAt, &archivedAt); err != nil {
		return domain.Student{}, err
	}
	student.CreatedAt = createdAt.Time
	if archivedAt.valid {
		student.ArchivedAt = &archivedAt.Time
	}
	if telegramID.Valid {
		student.TelegramID = &telegramID.Int64
	}
	return student, nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// ImportNames adds students to the roster, skipping blank lines and names that
// already exist. It returns how many students were added.
func (r *StudentRepository) ImportNames(ctx context.Context, names []string) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("import students: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	added := 0
	for _, name := range names {
		name = strings.Join(strings.Fields(name), " ")
		if name == "" {
			continue
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO students(full_name, role) VALUES (?, 'student')
			ON CONFLICT(full_name) DO NOTHING`, name)
		if err != nil {
			return 0, fmt.Errorf("import student %q: %w", name, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("import student %q: %w", name, err)
		}
		added += int(affected)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("import students: commit: %w", err)
	}
	return added, nil
}

// Rename changes a person's name. Another person with the same name gives ErrNameTaken.
func (r *StudentRepository) Rename(ctx context.Context, studentID int64, name string) error {
	result, err := r.db.ExecContext(ctx, `UPDATE students SET full_name = ? WHERE id = ?`, name, studentID)
	if err != nil {
		var sqliteErr *sqlitedriver.Error
		if errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
			return fmt.Errorf("rename student %d: %w", studentID, domain.ErrNameTaken)
		}
		return fmt.Errorf("rename student %d: %w", studentID, err)
	}
	return requireOneRow(result, fmt.Sprintf("rename student %d", studentID))
}

// Remove deletes a person, or archives them when they have payments, so that
// payment history is never lost. A pending registration request is dropped
// either way.
func (r *StudentRepository) Remove(ctx context.Context, studentID int64) (archived bool, err error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("remove student %d: begin: %w", studentID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM pending_registrations WHERE student_id = ?`, studentID); err != nil {
		return false, fmt.Errorf("remove student %d: drop registration request: %w", studentID, err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM payments WHERE student_id = ?)`, studentID).Scan(&archived); err != nil {
		return false, fmt.Errorf("remove student %d: check payments: %w", studentID, err)
	}
	var result sql.Result
	if archived {
		result, err = tx.ExecContext(ctx, `UPDATE students SET archived_at = CURRENT_TIMESTAMP, telegram_id = NULL
			WHERE id = ? AND archived_at IS NULL`, studentID)
	} else {
		if _, err := tx.ExecContext(ctx, `DELETE FROM reminder_state WHERE student_id = ?`, studentID); err != nil {
			return false, fmt.Errorf("remove student %d: drop reminder state: %w", studentID, err)
		}
		result, err = tx.ExecContext(ctx, `DELETE FROM students WHERE id = ?`, studentID)
	}
	if err != nil {
		return false, fmt.Errorf("remove student %d: %w", studentID, err)
	}
	if err := requireOneRow(result, fmt.Sprintf("remove student %d", studentID)); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("remove student %d: commit: %w", studentID, err)
	}
	return archived, nil
}

// Restore returns an archived person to the roster. They are not linked to
// Telegram, so they pick their name again at /start.
func (r *StudentRepository) Restore(ctx context.Context, studentID int64) error {
	result, err := r.db.ExecContext(ctx, `UPDATE students SET archived_at = NULL WHERE id = ? AND archived_at IS NOT NULL`, studentID)
	if err != nil {
		return fmt.Errorf("restore student %d: %w", studentID, err)
	}
	return requireOneRow(result, fmt.Sprintf("restore student %d", studentID))
}

// requireOneRow turns "nothing changed" into sql.ErrNoRows, which the bot
// reports as a record that has been changed or removed meanwhile.
func requireOneRow(result sql.Result, action string) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	if affected != 1 {
		return fmt.Errorf("%s: %w", action, sql.ErrNoRows)
	}
	return nil
}
