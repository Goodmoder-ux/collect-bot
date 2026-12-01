package telegram

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/Goodmoder-ux/collect-bot/internal/domain"
)

// fakePayments implements only what the matching flow reads; other methods panic.
type fakePayments struct {
	domain.PaymentRepository
	payments []domain.Payment
	paid     map[[2]int64]bool // {studentID, collectionID}
}

func (f *fakePayments) GetByID(_ context.Context, id int64) (domain.Payment, error) {
	for _, payment := range f.payments {
		if payment.ID == id {
			return payment, nil
		}
	}
	return domain.Payment{}, sql.ErrNoRows
}

func (f *fakePayments) ExistsForStudentCollection(_ context.Context, studentID, collectionID int64) (bool, error) {
	return f.paid[[2]int64{studentID, collectionID}], nil
}

type fakeStudents struct {
	domain.StudentRepository
	registered []domain.Student
}

func (f *fakeStudents) ListRegistered(context.Context) ([]domain.Student, error) {
	return f.registered, nil
}

func testMatchWorkflow() unmatchedWorkflow {
	return unmatchedWorkflow{
		payments: &fakePayments{
			payments: []domain.Payment{{ID: 9, Amount: 15000, CommentRaw: "квіти"}},
			paid:     map[[2]int64]bool{{2, 3}: true, {2, 4}: true},
		},
		students: &fakeStudents{registered: []domain.Student{
			{ID: 1, FullName: "Петренко Іван"},
			{ID: 2, FullName: "Коваль Олена"},
		}},
		collections: testCollections(),
	}
}

func TestMatchFlowHasBackButtons(t *testing.T) {
	w := testMatchWorkflow()

	c := &fakeContext{data: "9"}
	if err := w.chooseStudent(c); err != nil {
		t.Fatal(err)
	}
	want := []string{"match_student|9|1", "match_back_payment|9"}
	if got := c.buttons(); !slices.Equal(got, want) {
		t.Fatalf("person step buttons = %v, want %v", got, want)
	}

	c = &fakeContext{data: "9|1"}
	if err := w.chooseCollection(c); err != nil {
		t.Fatal(err)
	}
	want = []string{"match_collection|9|1|3", "match_collection|9|1|4", "match_back_students|9"}
	if got := c.buttons(); !slices.Equal(got, want) {
		t.Fatalf("collection step buttons = %v, want %v", got, want)
	}

	c = &fakeContext{data: "9|1|3"}
	if err := w.confirm(c); err != nil {
		t.Fatal(err)
	}
	want = []string{"match_confirm|9|1|3", "match_cancel|9|1|3", "match_back_collections|9|1"}
	if got := c.buttons(); !slices.Equal(got, want) {
		t.Fatalf("confirm step buttons = %v, want %v", got, want)
	}
}

func TestMatchFlowBackFromEmptySteps(t *testing.T) {
	w := testMatchWorkflow()
	c := &fakeContext{data: "9|2"}
	if err := w.chooseCollection(c); err != nil {
		t.Fatal(err)
	}
	if got := c.buttons(); !slices.Equal(got, []string{"match_back_students|9"}) {
		t.Fatalf("buttons = %v, want only the back button for a person who paid everything", got)
	}

	w.students = &fakeStudents{}
	c = &fakeContext{data: "9"}
	if err := w.chooseStudent(c); err != nil {
		t.Fatal(err)
	}
	if got := c.buttons(); !slices.Equal(got, []string{"match_back_payment|9"}) {
		t.Fatalf("buttons = %v, want only the back button when nobody can be chosen", got)
	}
}

func TestMatchFlowBackToPayment(t *testing.T) {
	w := testMatchWorkflow()
	c := &fakeContext{data: "9"}
	if err := w.showPayment(c); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(c.edited[0], "Коментар: квіти") {
		t.Fatalf("text = %q, want the payment description", c.edited[0])
	}
	if got := c.buttons(); !slices.Equal(got, []string{"match_payment|9"}) {
		t.Fatalf("buttons = %v, want the match button", got)
	}

	studentID := int64(1)
	w.payments.(*fakePayments).payments[0].StudentID = &studentID
	c = &fakeContext{data: "9"}
	if err := w.showPayment(c); err != nil {
		t.Fatal(err)
	}
	if c.edited[0] != alreadyMatchedText || len(c.buttons()) != 0 {
		t.Fatalf("matched payment: text = %q, buttons = %v", c.edited[0], c.buttons())
	}
}
