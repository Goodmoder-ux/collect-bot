package telegram

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Goodmoder-ux/collect-bot/internal/domain"
	"github.com/Goodmoder-ux/collect-bot/internal/service"
	"gopkg.in/telebot.v3"
)

type collectionWizardStep uint8

const (
	collectionWizardTitle collectionWizardStep = iota + 1
	collectionWizardAmount
	collectionWizardDate
)

type collectionWizardState struct {
	step     collectionWizardStep
	title    string
	amount   int64
	deadline time.Time
}

type collectionWizard struct {
	mu    sync.Mutex
	state map[int64]collectionWizardState
	repo  domain.CollectionRepository
	admin int64
	// announce tells registered students about a new collection and reports
	// how many of them were reached.
	announce func(domain.Collection) (sent, total int)
}

func newCollectionWizard(repo domain.CollectionRepository, adminID int64, announce func(domain.Collection) (sent, total int)) *collectionWizard {
	return &collectionWizard{state: make(map[int64]collectionWizardState), repo: repo, admin: adminID, announce: announce}
}

func (w *collectionWizard) start(c telebot.Context) error {
	if c.Sender() == nil {
		return fmt.Errorf("collection wizard: missing sender")
	}
	w.mu.Lock()
	w.state[c.Sender().ID] = collectionWizardState{step: collectionWizardTitle}
	w.mu.Unlock()
	return c.Send("Крок 1/3. Введіть назву збору:")
}

// reset forgets an unfinished wizard, for when the admin starts something else.
func (w *collectionWizard) reset(userID int64) {
	w.mu.Lock()
	delete(w.state, userID)
	w.mu.Unlock()
}

func (w *collectionWizard) cancel(c telebot.Context) error {
	if c.Sender() == nil {
		return fmt.Errorf("collection wizard: missing sender")
	}
	w.mu.Lock()
	_, ok := w.state[c.Sender().ID]
	delete(w.state, c.Sender().ID)
	w.mu.Unlock()
	if !ok {
		return c.Send("Немає активної операції для скасування.")
	}
	return c.Send("Створення збору скасовано.")
}

func (w *collectionWizard) text(c telebot.Context) error {
	if c.Sender() == nil {
		return nil
	}
	if c.Sender().ID != w.admin {
		return nil
	}
	w.mu.Lock()
	state, ok := w.state[c.Sender().ID]
	w.mu.Unlock()
	if !ok {
		return nil
	}
	value := strings.TrimSpace(c.Text())
	if value == "" {
		return c.Send("Значення не може бути порожнім. Спробуйте ще раз або скасуйте операцію командою /cancel:")
	}
	switch state.step {
	case collectionWizardTitle:
		state.title = value
		state.step = collectionWizardAmount
		w.save(c.Sender().ID, state)
		return c.Send("Крок 2/3. Введіть суму в гривнях (наприклад, 100 або 100.50):")
	case collectionWizardAmount:
		amount, err := parseHryvnia(value)
		if err != nil {
			return c.Send("Некоректна сума. Введіть додатне число гривень, наприклад 100 або 100.50:")
		}
		state.amount = amount
		state.step = collectionWizardDate
		w.save(c.Sender().ID, state)
		return c.Send("Крок 3/3. Оберіть дедлайн:", collectionDeadlineMarkup())
	case collectionWizardDate:
		deadline, err := time.ParseInLocation("2006-01-02", value, time.Local)
		if err != nil {
			return c.Send("Некоректна дата. Введіть дату у форматі YYYY-MM-DD:")
		}
		state.deadline = endOfDay(deadline)
		w.save(c.Sender().ID, state)
		return w.confirm(c, state)
	default:
		return nil
	}
}

func (w *collectionWizard) deadline(c telebot.Context) error {
	if c.Sender() == nil {
		return fmt.Errorf("collection wizard: missing sender")
	}
	w.mu.Lock()
	state, ok := w.state[c.Sender().ID]
	w.mu.Unlock()
	if !ok || state.step != collectionWizardDate {
		return c.Respond()
	}
	switch c.Data() {
	case "3d":
		state.deadline = endOfDay(time.Now().AddDate(0, 0, 3))
	case "7d":
		state.deadline = endOfDay(time.Now().AddDate(0, 0, 7))
	case "custom":
		w.save(c.Sender().ID, state)
		if err := c.Respond(); err != nil {
			return err
		}
		return c.Send("Введіть власну дату у форматі YYYY-MM-DD.\nНаприклад: 2026-12-31")
	default:
		return fmt.Errorf("collection wizard: unknown deadline option %q", c.Data())
	}
	w.save(c.Sender().ID, state)
	if err := c.Respond(); err != nil {
		return fmt.Errorf("collection wizard: answer deadline callback: %w", err)
	}
	return w.confirm(c, state)
}

func (w *collectionWizard) confirm(c telebot.Context, state collectionWizardState) error {
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(
		telebot.Btn{Unique: "collection_confirm", Text: "✅ Створити збір", Data: "confirm"},
		telebot.Btn{Unique: "collection_cancel", Text: "❌ Скасувати", Data: "cancel"},
	))
	text := fmt.Sprintf(
		"Перевірте дані збору:\nНазва: %s\nСума: %s\nДедлайн: %s",
		state.title, formatMoney(state.amount), state.deadline.Format("02.01.2006 15:04"))
	active, err := w.repo.ListActive(context.Background())
	if err != nil {
		return fmt.Errorf("collection wizard: list active collections: %w", err)
	}
	return c.Send(text+sameAmountWarning(active, state.amount), markup)
}

// sameAmountWarning explains how payments are split when an active collection
// already has the amount of the one being created.
func sameAmountWarning(active []domain.Collection, amount int64) string {
	for _, collection := range active {
		if collection.Amount == amount {
			return fmt.Sprintf("\n\n⚠️ Уже є активний збір «%s» на таку саму суму. "+
				"Платіж учасника автоматично піде до того з цих зборів, який він ще не оплатив і в якого ближчий дедлайн.",
				collection.Title)
		}
	}
	return ""
}

func (w *collectionWizard) confirmCallback(c telebot.Context) error {
	if c.Sender() == nil {
		return fmt.Errorf("collection wizard: missing sender")
	}
	w.mu.Lock()
	state, ok := w.state[c.Sender().ID]
	if ok {
		delete(w.state, c.Sender().ID)
	}
	w.mu.Unlock()
	if !ok {
		return newUserError("Ця дія вже неактуальна. Щоб створити збір, почніть заново: /newcollection")
	}
	if err := c.Respond(); err != nil {
		return err
	}
	if c.Data() == "cancel" {
		return c.Edit("Створення збору скасовано.")
	}
	id, err := w.repo.Create(context.Background(), state.title, state.amount, state.deadline)
	if err != nil {
		return fmt.Errorf("collection wizard: create collection: %w", err)
	}
	sent, total := w.announce(domain.Collection{
		ID: id, Title: state.title, Amount: state.amount, DeadlineAt: state.deadline, Status: "active",
	})
	return c.Edit(collectionCreatedText(state.title, sent, total))
}

func collectionCreatedText(title string, sent, total int) string {
	text := fmt.Sprintf("✅ Збір «%s» створено.\n", title)
	switch {
	case total == 0:
		return text + "Зареєстрованих учасників ще немає, тож сповіщення нікому не надіслано."
	case sent == total:
		return text + fmt.Sprintf("Сповіщення отримали всі зареєстровані учасники (%d).", total)
	default:
		return text + fmt.Sprintf("Сповіщення отримали %d з %d зареєстрованих учасників. Решта, ймовірно, заблокували бота.", sent, total)
	}
}

func (w *collectionWizard) save(telegramID int64, state collectionWizardState) {
	w.mu.Lock()
	w.state[telegramID] = state
	w.mu.Unlock()
}

func collectionDeadlineMarkup() *telebot.ReplyMarkup {
	markup := &telebot.ReplyMarkup{}
	markup.Inline(
		markup.Row(telebot.Btn{Unique: "collection_deadline", Text: "Через 3 дні", Data: "3d"}),
		markup.Row(telebot.Btn{Unique: "collection_deadline", Text: "Через тиждень", Data: "7d"}),
		markup.Row(telebot.Btn{Unique: "collection_deadline", Text: "Своя дата (YYYY-MM-DD)", Data: "custom"}),
	)
	return markup
}

func parseHryvnia(value string) (int64, error) {
	value = strings.TrimSpace(strings.ReplaceAll(value, ",", "."))
	parts := strings.Split(value, ".")
	if len(parts) > 2 || parts[0] == "" {
		return 0, fmt.Errorf("invalid amount")
	}
	if strings.HasPrefix(parts[0], "-") {
		return 0, fmt.Errorf("amount must be positive")
	}
	whole, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || whole < 0 {
		return 0, fmt.Errorf("invalid whole amount")
	}
	fraction := "0"
	if len(parts) == 2 {
		if len(parts[1]) > 2 || parts[1] == "" {
			return 0, fmt.Errorf("invalid kopecks")
		}
		fraction = parts[1]
	}
	if len(fraction) == 1 {
		fraction += "0"
	}
	if len(fraction) == 0 {
		fraction = "00"
	}
	kopecks, err := strconv.ParseInt(fraction, 10, 64)
	if err != nil || kopecks < 0 {
		return 0, fmt.Errorf("invalid kopecks")
	}
	if whole > (math.MaxInt64-kopecks)/100 {
		return 0, fmt.Errorf("amount overflows integer")
	}
	amount := whole*100 + kopecks
	if amount <= 0 {
		return 0, fmt.Errorf("amount must be positive")
	}
	return amount, nil
}

func endOfDay(value time.Time) time.Time {
	return time.Date(value.Year(), value.Month(), value.Day(), 23, 59, 59, 0, value.Location())
}

type unmatchedWorkflow struct {
	payments    domain.PaymentRepository
	students    domain.StudentRepository
	collections domain.CollectionRepository
	matcher     *service.PaymentMatcher
}

func (w unmatchedWorkflow) list(c telebot.Context) error {
	items, err := w.payments.ListUnmatched(context.Background())
	if err != nil {
		return fmt.Errorf("unmatched workflow: list payments: %w", err)
	}
	if len(items) == 0 {
		return c.Send("Нерозпізнаних платежів немає.")
	}
	for _, payment := range items {
		if _, err := c.Bot().Send(c.Recipient(), unmatchedPaymentText(payment), matchPaymentMarkup(payment.ID)); err != nil {
			return fmt.Errorf("unmatched workflow: send payment %d: %w", payment.ID, err)
		}
	}
	return nil
}

// matchPaymentMarkup holds the button that starts matching a payment by hand.
func matchPaymentMarkup(paymentID int64) *telebot.ReplyMarkup {
	markup := &telebot.ReplyMarkup{}
	markup.Inline(markup.Row(telebot.Btn{
		Unique: "match_payment", Text: "🧩 Прив'язати", Data: strconv.FormatInt(paymentID, 10),
	}))
	return markup
}

// backButton returns to an earlier step of the matching flow; data is what
// that step's own button carried.
func backButton(unique, data string) telebot.Btn {
	return telebot.Btn{Unique: unique, Text: "↩️ Назад", Data: data}
}

// showPayment is the step before choosing a person: the payment with its match button.
func (w unmatchedWorkflow) showPayment(c telebot.Context) error {
	paymentID, err := parseCallbackID(c.Data(), "payment")
	if err != nil {
		return err
	}
	payment, err := w.payments.GetByID(context.Background(), paymentID)
	if err != nil {
		return fmt.Errorf("unmatched workflow: get payment %d: %w", paymentID, err)
	}
	if err := c.Respond(); err != nil {
		return err
	}
	if payment.StudentID != nil {
		return c.Edit(alreadyMatchedText)
	}
	return c.Edit(unmatchedPaymentText(payment), matchPaymentMarkup(payment.ID))
}

func (w unmatchedWorkflow) chooseStudent(c telebot.Context) error {
	paymentID, err := strconv.ParseInt(c.Data(), 10, 64)
	if err != nil {
		return fmt.Errorf("unmatched workflow: invalid payment ID: %w", err)
	}
	students, err := w.students.ListRegistered(context.Background())
	if err != nil {
		return fmt.Errorf("unmatched workflow: list students: %w", err)
	}
	active, err := w.collections.ListActive(context.Background())
	if err != nil {
		return fmt.Errorf("unmatched workflow: list active collections: %w", err)
	}
	markup := &telebot.ReplyMarkup{}
	rows := make([]telebot.Row, 0, len(students)+1)
	for _, student := range students {
		unpaid := false
		for _, collection := range active {
			paid, err := w.payments.ExistsForStudentCollection(context.Background(), student.ID, collection.ID)
			if err != nil {
				return fmt.Errorf("unmatched workflow: check student %d payment: %w", student.ID, err)
			}
			if !paid {
				unpaid = true
				break
			}
		}
		if !unpaid {
			continue
		}
		rows = append(rows, markup.Row(telebot.Btn{
			Unique: "match_student", Text: student.FullName,
			Data: fmt.Sprintf("%d|%d", paymentID, student.ID),
		}))
	}
	text := "Оберіть учасника для платежу:"
	if len(rows) == 0 {
		text = "Немає учасників, які ще не сплатили активні збори."
	}
	rows = append(rows, markup.Row(backButton("match_back_payment", strconv.FormatInt(paymentID, 10))))
	markup.Inline(rows...)
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit(text, markup)
}

func (w unmatchedWorkflow) chooseCollection(c telebot.Context) error {
	parts := strings.Split(c.Data(), "|")
	if len(parts) != 2 {
		return fmt.Errorf("unmatched workflow: invalid student selection")
	}
	collections, err := w.collections.ListActive(context.Background())
	if err != nil {
		return fmt.Errorf("unmatched workflow: list collections: %w", err)
	}
	studentID, err := parseCallbackID(parts[1], "student")
	if err != nil {
		return err
	}
	markup := &telebot.ReplyMarkup{}
	rows := make([]telebot.Row, 0, len(collections)+1)
	for _, collection := range collections {
		// A student can pay a collection only once, so paid ones are not offered.
		paid, err := w.payments.ExistsForStudentCollection(context.Background(), studentID, collection.ID)
		if err != nil {
			return fmt.Errorf("unmatched workflow: check student %d payment: %w", studentID, err)
		}
		if paid {
			continue
		}
		rows = append(rows, markup.Row(telebot.Btn{
			Unique: "match_collection", Text: fmt.Sprintf("%s (%s)", collection.Title, formatMoney(collection.Amount)),
			Data: fmt.Sprintf("%s|%d", c.Data(), collection.ID),
		}))
	}
	text := "Оберіть активний збір:"
	if len(rows) == 0 {
		text = "Цей учасник уже оплатив усі активні збори."
	}
	rows = append(rows, markup.Row(backButton("match_back_students", parts[0])))
	markup.Inline(rows...)
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit(text, markup)
}

func (w unmatchedWorkflow) confirm(c telebot.Context) error {
	parts := strings.Split(c.Data(), "|")
	if len(parts) != 3 {
		return fmt.Errorf("unmatched workflow: invalid collection selection")
	}
	markup := &telebot.ReplyMarkup{}
	markup.Inline(
		markup.Row(
			telebot.Btn{Unique: "match_confirm", Text: "✅ Підтвердити", Data: c.Data()},
			telebot.Btn{Unique: "match_cancel", Text: "❌ Скасувати", Data: c.Data()},
		),
		markup.Row(backButton("match_back_collections", parts[0]+"|"+parts[1])),
	)
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit(fmt.Sprintf("Підтвердити прив'язку платежу #%s до учасника #%s та збору #%s?", parts[0], parts[1], parts[2]), markup)
}

func (w unmatchedWorkflow) execute(c telebot.Context) error {
	parts := strings.Split(c.Data(), "|")
	if len(parts) != 3 {
		return fmt.Errorf("unmatched workflow: invalid confirmation")
	}
	paymentID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return fmt.Errorf("unmatched workflow: invalid payment ID: %w", err)
	}
	studentID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return fmt.Errorf("unmatched workflow: invalid student ID: %w", err)
	}
	collectionID, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return fmt.Errorf("unmatched workflow: invalid collection ID: %w", err)
	}
	// The matcher notifies the student; a failed notification does not fail the match.
	if err := w.matcher.MatchManually(context.Background(), paymentID, studentID, collectionID); err != nil {
		return fmt.Errorf("unmatched workflow: match payment: %w", err)
	}
	if err := c.Respond(); err != nil {
		return err
	}
	return c.Edit("Платіж успішно прив'язано.")
}
