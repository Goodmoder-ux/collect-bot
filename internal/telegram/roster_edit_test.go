package telegram

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Goodmoder-ux/collect-bot/internal/domain"
)

func (f *fakePayments) ListForStudent(_ context.Context, studentID int64) ([]domain.Payment, error) {
	var result []domain.Payment
	for _, payment := range f.payments {
		if payment.StudentID != nil && *payment.StudentID == studentID {
			result = append(result, payment)
		}
	}
	return result, nil
}

type sentNote struct {
	to   int64
	text string
}

func editTestRoster() (*fakeRoster, *rosterRename, *[]sentNote) {
	linked := int64(500)
	repo := &fakeRoster{roster: []domain.Student{
		{ID: 1, FullName: "Сокіл", TelegramID: &linked},
		{ID: 2, FullName: "Вовк"},
	}, withPayments: map[int64]bool{1: true}}
	var notes []sentNote
	rename := newRosterRename(repo, testAdminID, func(to int64, text string) bool {
		notes = append(notes, sentNote{to, text})
		return true
	})
	return repo, rename, &notes
}

func TestRenameFlow(t *testing.T) {
	repo, rename, notes := editTestRoster()
	if err := rename.start(&fakeContext{data: "1"}); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		"вовк":       "уже є у списку",
		"Сокіл":      "поточний позивний",
		"Грім\nГрак": "один позивний",
		"   ":        "не може бути порожнім",
		strings.Repeat("я", rosterMaxNameLength+1): "задовгий",
	} {
		c := &fakeContext{text: text}
		if handled, err := rename.text(c); !handled || err != nil {
			t.Fatalf("%q: handled = %v, err = %v", text, handled, err)
		}
		if len(c.sent) != 1 || !strings.Contains(c.sent[0], want) || len(c.buttons()) != 0 {
			t.Fatalf("%q: reply = %q, want it to say %q without buttons", text, c.sent, want)
		}
	}

	c := &fakeContext{text: " Яструб "}
	if _, err := rename.text(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.sent[0], "«Сокіл» на «Яструб»") {
		t.Fatalf("confirmation = %q", c.sent[0])
	}
	if got := c.buttons(); !slices.Equal(got, []string{"rename_confirm|1", "rename_cancel|1"}) {
		t.Fatalf("buttons = %v", got)
	}
	if repo.roster[0].FullName != "Сокіл" {
		t.Fatal("renamed before confirmation")
	}
	if handled, _ := rename.text(&fakeContext{text: "Грім"}); handled {
		t.Fatal("once a name is proposed, further text belongs to other handlers")
	}

	c = &fakeContext{data: "1"}
	if err := rename.confirm(c); err != nil {
		t.Fatal(err)
	}
	if repo.roster[0].FullName != "Яструб" {
		t.Fatalf("name = %q, want Яструб", repo.roster[0].FullName)
	}
	if len(*notes) != 1 || (*notes)[0].to != 500 || !strings.Contains((*notes)[0].text, "«Яструб»") {
		t.Fatalf("notifications = %v, want the linked person told the new callsign", *notes)
	}
	if !strings.Contains(c.edited[0], "«Сокіл» → «Яструб»") {
		t.Fatalf("result = %q", c.edited[0])
	}
	var ue *userError
	if err := rename.confirm(&fakeContext{data: "1"}); !errors.As(err, &ue) {
		t.Fatalf("second confirmation: err = %v, want a user-facing error", err)
	}
}

func TestRenameCaseOnlyAndUnlinkedPerson(t *testing.T) {
	repo, rename, notes := editTestRoster()
	_ = rename.start(&fakeContext{data: "2"})
	if _, err := rename.text(&fakeContext{text: "ВОВК"}); err != nil {
		t.Fatal(err)
	}
	if err := rename.confirm(&fakeContext{data: "2"}); err != nil {
		t.Fatal(err)
	}
	if repo.roster[1].FullName != "ВОВК" || len(*notes) != 0 {
		t.Fatalf("name = %q, notes = %v; want a case change allowed and nobody to notify", repo.roster[1].FullName, *notes)
	}
}

func TestRenameConfirmForAnotherPersonIsStale(t *testing.T) {
	repo, rename, _ := editTestRoster()
	_ = rename.start(&fakeContext{data: "2"})
	_, _ = rename.text(&fakeContext{text: "Грім"})
	var ue *userError
	if err := rename.confirm(&fakeContext{data: "1"}); !errors.As(err, &ue) || repo.roster[0].FullName != "Сокіл" {
		t.Fatalf("err = %v, name = %q; an old button must not rename someone else", err, repo.roster[0].FullName)
	}
}

func TestRemoveAndRestore(t *testing.T) {
	repo, _, _ := editTestRoster()
	b := &Bot{students: repo}
	payments := &fakePayments{payments: []domain.Payment{{ID: 1, StudentID: ptr(int64(1))}}}

	c := &fakeContext{data: "1"}
	if err := b.confirmStudentRemove(c, payments); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.edited[0], "в архів") || !strings.Contains(c.edited[0], "відв'язано") {
		t.Fatalf("confirmation for a linked person with payments = %q", c.edited[0])
	}
	if got := c.buttons(); !slices.Equal(got, []string{"admin_student_remove_confirm|1", "admin_student_back|1"}) {
		t.Fatalf("buttons = %v", got)
	}

	c = &fakeContext{data: "2"}
	if err := b.confirmStudentRemove(c, payments); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.edited[0], "не можна скасувати") {
		t.Fatalf("confirmation for a person without payments = %q", c.edited[0])
	}

	c = &fakeContext{data: "1"}
	if err := b.removeStudent(c); err != nil {
		t.Fatal(err)
	}
	if repo.roster[0].ArchivedAt == nil || !strings.Contains(c.edited[0], "архів") {
		t.Fatalf("person with payments: archived = %v, text = %q", repo.roster[0].ArchivedAt, c.edited[0])
	}
	c = &fakeContext{data: "2"}
	if err := b.removeStudent(c); err != nil {
		t.Fatal(err)
	}
	if len(repo.roster) != 1 || !strings.Contains(c.edited[0], "видалено") {
		t.Fatalf("person without payments: roster = %v, text = %q", repo.roster, c.edited[0])
	}

	c = &fakeContext{data: "1"}
	if err := b.restoreStudent(c); err != nil {
		t.Fatal(err)
	}
	if repo.roster[0].ArchivedAt != nil || !strings.Contains(c.edited[0], "/start") {
		t.Fatalf("restore: archived = %v, text = %q", repo.roster[0].ArchivedAt, c.edited[0])
	}
}

func TestProfileButtons(t *testing.T) {
	archivedAt := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	linked := int64(500)
	repo := &fakeRoster{roster: []domain.Student{
		{ID: 1, FullName: "Сокіл", TelegramID: &linked},
		{ID: 2, FullName: "Грак", ArchivedAt: &archivedAt},
	}}
	b := &Bot{students: repo}
	c := &fakeContext{data: "1"}
	if err := b.showStudentProfile(c, &fakePayments{}, testCollections()); err != nil {
		t.Fatal(err)
	}
	want := []string{"admin_students_back|", "admin_student_unlink|1", "rename_start|1", "admin_student_remove|1"}
	if got := c.buttons(); !slices.Equal(got, want) {
		t.Fatalf("active profile buttons = %v, want %v", got, want)
	}
	c = &fakeContext{data: "2"}
	if err := b.showStudentProfile(c, &fakePayments{}, testCollections()); err != nil {
		t.Fatal(err)
	}
	want = []string{"admin_students_back|", "rename_start|2", "admin_student_restore|2"}
	if got := c.buttons(); !slices.Equal(got, want) || !strings.Contains(c.edited[0], "в архіві з") {
		t.Fatalf("archived profile: buttons = %v, text = %q", got, c.edited[0])
	}
}

func ptr[T any](value T) *T { return &value }

func (f *fakeRoster) ListRegistered(context.Context) ([]domain.Student, error) {
	var result []domain.Student
	for _, student := range f.roster {
		if student.TelegramID != nil && student.ArchivedAt == nil {
			result = append(result, student)
		}
	}
	return result, nil
}

func (f *fakePayments) ListForCollection(_ context.Context, collectionID int64) ([]domain.Payment, error) {
	var result []domain.Payment
	for _, payment := range f.payments {
		if payment.CollectionID != nil && *payment.CollectionID == collectionID {
			result = append(result, payment)
		}
	}
	return result, nil
}

func TestStatusKeepsArchivedPayers(t *testing.T) {
	archivedAt := time.Now()
	repo := &fakeRoster{roster: []domain.Student{
		{ID: 1, FullName: "Сокіл", TelegramID: ptr(int64(500))},
		{ID: 2, FullName: "Грак", ArchivedAt: &archivedAt},
	}}
	payments := &fakePayments{payments: []domain.Payment{
		{ID: 1, Amount: 15000, StudentID: ptr(int64(2)), CollectionID: ptr(int64(3)), MatchMethod: "auto"},
	}}
	b := &Bot{students: repo}
	c := &fakeContext{}
	if err := b.sendCollectionStatus(c, 3, testCollections(), payments, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Сплачено: 1/2 (50%)", "✅ Грак (в архіві)", "❌ Сокіл"} {
		if !strings.Contains(c.sent[0], want) {
			t.Fatalf("status = %q, want it to contain %q", c.sent[0], want)
		}
	}
}
