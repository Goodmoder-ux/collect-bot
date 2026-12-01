package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/Goodmoder-ux/collect-bot/internal/domain"
)

func importOne(t *testing.T, students *StudentRepository, name string) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := students.ImportNames(ctx, []string{name}); err != nil {
		t.Fatal(err)
	}
	found, err := students.Search(ctx, name)
	if err != nil || len(found) != 1 {
		t.Fatalf("search %q: %v, %v", name, found, err)
	}
	return found[0].ID
}

func TestRemoveDeletesPersonWithoutPayments(t *testing.T) {
	ctx := context.Background()
	db := repositoryTestDB(t)
	students := NewStudentRepository(db)
	collections := NewCollectionRepository(db)
	reminders := NewReminderRepository(db)
	id := importOne(t, students, "Сокіл")
	if err := students.CreatePendingRegistration(ctx, 77, id, "sokil"); err != nil {
		t.Fatal(err)
	}
	collectionID, err := collections.Create(ctx, "Квіти", 15000, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := reminders.SetLastSent(ctx, collectionID, id, time.Now()); err != nil {
		t.Fatal(err)
	}

	archived, err := students.Remove(ctx, id)
	if err != nil || archived {
		t.Fatalf("Remove() = %v, %v; want a plain delete", archived, err)
	}
	if _, err := students.GetByID(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetByID after delete: err = %v, want sql.ErrNoRows", err)
	}
	if _, err := students.Remove(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second Remove: err = %v, want sql.ErrNoRows", err)
	}
	if added, _ := students.ImportNames(ctx, []string{"Сокіл"}); added != 1 {
		t.Fatal("a deleted callsign should be free to add again")
	}
}

func TestRemoveArchivesPersonWithPayments(t *testing.T) {
	ctx := context.Background()
	db := repositoryTestDB(t)
	students := NewStudentRepository(db)
	collections := NewCollectionRepository(db)
	payments := NewPaymentRepository(db)
	id := importOne(t, students, "Вовк")
	if err := students.SetTelegramID(ctx, id, 55); err != nil {
		t.Fatal(err)
	}
	collectionID, err := collections.Create(ctx, "Квіти", 15000, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := payments.Create(ctx, domain.Payment{MonoTxID: "tx", Amount: 15000, ReceivedAt: time.Now(),
		StudentID: &id, CollectionID: &collectionID, MatchMethod: "auto", MatchedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	archived, err := students.Remove(ctx, id)
	if err != nil || !archived {
		t.Fatalf("Remove() = %v, %v; want the person archived", archived, err)
	}
	student, err := students.GetByID(ctx, id)
	if err != nil || student.ArchivedAt == nil || student.TelegramID != nil {
		t.Fatalf("archived person = %+v, %v; want archived and unlinked", student, err)
	}
	if history, _ := payments.ListForStudent(ctx, id); len(history) != 1 {
		t.Fatalf("payment history = %v, want it kept", history)
	}
	for name, list := range map[string]func(context.Context) ([]domain.Student, error){
		"registered": students.ListRegistered, "unregistered": students.ListUnregistered,
	} {
		if people, _ := list(ctx); len(people) != 0 {
			t.Fatalf("%s list = %v, want the archived person left out", name, people)
		}
	}
	if err := students.SetTelegramID(ctx, id, 56); err == nil {
		t.Fatal("an archived person must not be linked to Telegram")
	}

	if err := students.Restore(ctx, id); err != nil {
		t.Fatal(err)
	}
	if people, _ := students.ListUnregistered(ctx); len(people) != 1 {
		t.Fatalf("after restore unregistered = %v, want the person offered at /start again", people)
	}
	if err := students.Restore(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("restoring someone not archived: err = %v, want sql.ErrNoRows", err)
	}
}

func TestRename(t *testing.T) {
	ctx := context.Background()
	students := NewStudentRepository(repositoryTestDB(t))
	id := importOne(t, students, "Сокіл")
	importOne(t, students, "Вовк")

	if err := students.Rename(ctx, id, "Яструб"); err != nil {
		t.Fatal(err)
	}
	if student, _ := students.GetByID(ctx, id); student.FullName != "Яструб" {
		t.Fatalf("name = %q, want Яструб", student.FullName)
	}
	if err := students.Rename(ctx, id, "Вовк"); !errors.Is(err, domain.ErrNameTaken) {
		t.Fatalf("rename to a taken name: err = %v, want ErrNameTaken", err)
	}
	if err := students.Rename(ctx, 999, "Грім"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rename a missing person: err = %v, want sql.ErrNoRows", err)
	}
}
