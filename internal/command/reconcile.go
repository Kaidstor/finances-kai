package command

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Kaidstor/finances-kai/internal/api"
	"github.com/Kaidstor/finances-kai/internal/exit"
	"github.com/Kaidstor/finances-kai/internal/output"
)

const reconcileHelp = `finances-kai reconcile --input <файл.json|-> [флаги] — сверка выписки с обязательным превью изменений

По умолчанию работает строго в режиме чтения (dry-run): показывает diff-отчёт и не
меняет данные в приложении. Для записи (--apply) обязателен --plan-hash <sha256>
из предварительного отчёта: при наличии неоднозначностей или дрейфе базы запись
отменяется с кодом 2.

  finances-kai reconcile --input statement.json --request REQ-2026-09
  finances-kai reconcile --input statement.json --request REQ-2026-09 --json
  finances-kai reconcile --input - --request REQ-2026-09 --from 2026-09-01 --to 2026-09-30 --apply --plan-hash <sha256>`

const defaultFxDiffDescription = "Комиссия — курсовая разница"

type ReconcilePeriodInput struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type ReconcileInput struct {
	RequestID      string                   `json:"requestId,omitempty"`
	Period         ReconcilePeriodInput     `json:"period"`
	Counterparty   string                   `json:"counterparty,omitempty"`
	Currency       string                   `json:"currency,omitempty"`
	Operations     []ReconcileOperation     `json:"operations"`
	Reimbursements []ReconcileReimbursement `json:"reimbursements,omitempty"`
}

type ReconcileOperation struct {
	Line         int    `json:"line,omitempty"`
	ExternalID   string `json:"externalId,omitempty"`
	RequestID    string `json:"requestId,omitempty"`
	Date         string `json:"date"`
	PostedDate   string `json:"postedDate,omitempty"`
	Amount       string `json:"amount"`
	Currency     string `json:"currency,omitempty"`
	Merchant     string `json:"merchant,omitempty"`
	Description  string `json:"description,omitempty"`
	Tag          string `json:"tag,omitempty"`
	Counterparty string `json:"counterparty,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

type ReconcileReimbursement struct {
	Line         int    `json:"line,omitempty"`
	RequestID    string `json:"requestId,omitempty"`
	PaymentID    string `json:"paymentId,omitempty"`
	ExternalID   string `json:"externalId,omitempty"`
	Date         string `json:"date,omitempty"`
	Amount       string `json:"amount,omitempty"`
	Currency     string `json:"currency,omitempty"`
	Counterparty string `json:"counterparty,omitempty"`
	Tag          string `json:"tag,omitempty"`
	Description  string `json:"description,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

type ReconcilePeriodReport struct {
	From                  string `json:"from"`
	To                    string `json:"to"`
	ExistingEarliest      string `json:"existingEarliest,omitempty"`
	ExistingLatest        string `json:"existingLatest,omitempty"`
	ExistingCountInPeriod int    `json:"existingCountInPeriod"`
	OverlapWithExisting   bool   `json:"overlapWithExisting"`
}

type ReconcileCreateChange struct {
	Line           int    `json:"line"`
	ExternalID     string `json:"externalId,omitempty"`
	Kind           string `json:"kind"`
	Date           string `json:"date"`
	Amount         string `json:"amount"`
	Currency       string `json:"currency"`
	Description    string `json:"description,omitempty"`
	Tag            string `json:"tag,omitempty"`
	TagID          string `json:"tagId,omitempty"`
	Counterparty   string `json:"counterparty,omitempty"`
	CounterpartyID string `json:"counterpartyId,omitempty"`
	Status         string `json:"status"`
	CreatedID      string `json:"createdId,omitempty"`

	requestLineIdx int
}

type ReconcileMarkPaidChange struct {
	Line        int    `json:"line"`
	PaymentID   string `json:"paymentId"`
	Date        string `json:"date"`
	Amount      string `json:"amount"`
	Currency    string `json:"currency"`
	Description string `json:"description,omitempty"`
	FromStatus  string `json:"fromStatus"`
	ToStatus    string `json:"toStatus"`
	Applied     bool   `json:"applied,omitempty"`
}

type ReconcileChangesReport struct {
	Creates  []ReconcileCreateChange   `json:"creates"`
	MarkPaid []ReconcileMarkPaidChange `json:"markPaid"`
}

type ReconcileRequestLine struct {
	Line              int    `json:"line"`
	ExternalID        string `json:"externalId,omitempty"`
	Kind              string `json:"kind"`
	State             string `json:"state"`
	Date              string `json:"date"`
	Amount            string `json:"amount"`
	Currency          string `json:"currency"`
	Description       string `json:"description,omitempty"`
	Tag               string `json:"tag,omitempty"`
	Counterparty      string `json:"counterparty,omitempty"`
	ExistingPaymentID string `json:"existingPaymentId,omitempty"`
	CreatedPaymentID  string `json:"createdPaymentId,omitempty"`
}

type ReconcileReimbursementItem struct {
	Source      string `json:"source"`
	Line        int    `json:"line"`
	PaymentID   string `json:"paymentId,omitempty"`
	ExternalID  string `json:"externalId,omitempty"`
	Date        string `json:"date"`
	Amount      string `json:"amount"`
	Currency    string `json:"currency"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status"`
	Reason      string `json:"reason,omitempty"`
}

type ReconcilePaymentBrief struct {
	ID          string `json:"id"`
	Date        string `json:"date"`
	Amount      string `json:"amount"`
	Currency    string `json:"currency"`
	Status      string `json:"status"`
	Description string `json:"description,omitempty"`
}

type ReconcileUntouchedUnpaid struct {
	Count int                     `json:"count"`
	IDs   []string                `json:"ids"`
	Items []ReconcilePaymentBrief `json:"items"`
}

type ReconcileReimbursementsReport struct {
	AlreadyReimbursed    []ReconcileReimbursementItem `json:"alreadyReimbursed"`
	ToMarkPaid           []ReconcileReimbursementItem `json:"toMarkPaid"`
	UntouchedOtherUnpaid ReconcileUntouchedUnpaid     `json:"untouchedOtherUnpaid"`
}

type ReconcileDuplicate struct {
	Source            string `json:"source"`
	ItemSource        string `json:"itemSource"`
	Line              int    `json:"line"`
	ExternalID        string `json:"externalId,omitempty"`
	Date              string `json:"date,omitempty"`
	Amount            string `json:"amount,omitempty"`
	Currency          string `json:"currency,omitempty"`
	Description       string `json:"description,omitempty"`
	ExistingPaymentID string `json:"existingPaymentId,omitempty"`
	DuplicateOfLine   int    `json:"duplicateOfLine,omitempty"`
	Reason            string `json:"reason"`
}

type ReconcileSkipped struct {
	Source      string `json:"source"`
	Line        int    `json:"line"`
	ExternalID  string `json:"externalId,omitempty"`
	Date        string `json:"date,omitempty"`
	Amount      string `json:"amount,omitempty"`
	Currency    string `json:"currency,omitempty"`
	Description string `json:"description,omitempty"`
	Reason      string `json:"reason"`
	Explanation string `json:"explanation"`
}

type ReconcileAmbiguity struct {
	Number       int      `json:"number"`
	Source       string   `json:"source"`
	Line         int      `json:"line,omitempty"`
	ExternalID   string   `json:"externalId,omitempty"`
	Date         string   `json:"date,omitempty"`
	Amount       string   `json:"amount,omitempty"`
	Currency     string   `json:"currency,omitempty"`
	Description  string   `json:"description,omitempty"`
	Reason       string   `json:"reason"`
	Details      string   `json:"details"`
	CandidateIDs []string `json:"candidateIds,omitempty"`
	ActionNeeded string   `json:"actionNeeded"`
}

type ReconcileCurrencyTotal struct {
	Currency          string `json:"currency"`
	Purchases         string `json:"purchases"`
	Refunds           string `json:"refunds"`
	NetReimbursement  string `json:"netReimbursement"`
	AlreadyReimbursed string `json:"alreadyReimbursed"`
	ToMarkPaid        string `json:"toMarkPaid"`
	FxDiff            string `json:"fxDiff"`
}

type ReconcileSummary struct {
	OperationsInput      int `json:"operationsInput"`
	ReimbursementsInput  int `json:"reimbursementsInput"`
	Creates              int `json:"creates"`
	MarkPaid             int `json:"markPaid"`
	RequestLines         int `json:"requestLines"`
	AlreadyReimbursed    int `json:"alreadyReimbursed"`
	UntouchedOtherUnpaid int `json:"untouchedOtherUnpaid"`
	Duplicates           int `json:"duplicates"`
	Skipped              int `json:"skipped"`
	Ambiguities          int `json:"ambiguities"`
}

type ReconcileApplyResult struct {
	Partial            bool                      `json:"partial"`
	ConfirmedCreates   []ReconcileCreateChange   `json:"confirmedCreates"`
	UnknownCreates     []ReconcileCreateChange   `json:"unknownCreates"`
	NotStartedCreates  []ReconcileCreateChange   `json:"notStartedCreates"`
	ConfirmedMarkPaid  []ReconcileMarkPaidChange `json:"confirmedMarkPaid"`
	UnknownMarkPaid    []ReconcileMarkPaidChange `json:"unknownMarkPaid"`
	NotStartedMarkPaid []ReconcileMarkPaidChange `json:"notStartedMarkPaid"`
	RerunAdvice        string                    `json:"rerunAdvice,omitempty"`
}

type ReconcileReport struct {
	Mode             string                        `json:"mode"`
	Applied          bool                          `json:"applied"`
	PlanHash         string                        `json:"planHash"`
	RequestID        string                        `json:"requestId,omitempty"`
	Counterparty     string                        `json:"counterparty,omitempty"`
	Period           ReconcilePeriodReport         `json:"period"`
	Changes          ReconcileChangesReport        `json:"changes"`
	RequestLines     []ReconcileRequestLine        `json:"requestLines"`
	Reimbursements   ReconcileReimbursementsReport `json:"reimbursements"`
	Duplicates       []ReconcileDuplicate          `json:"duplicates"`
	Skipped          []ReconcileSkipped            `json:"skipped"`
	Ambiguities      []ReconcileAmbiguity          `json:"ambiguities"`
	TotalsByCurrency []ReconcileCurrencyTotal      `json:"totalsByCurrency"`
	Summary          ReconcileSummary              `json:"summary"`
	ApplyResult      *ReconcileApplyResult         `json:"applyResult,omitempty"`
}

func cmdReconcile(ctx context.Context, pr *output.Printer, args []string) error {
	fs, profile := newFlagSet(pr, "reconcile", reconcileHelp)
	inputPath := fs.String("input", "", "путь к JSON-файлу сверки или - для stdin")
	requestFlag := fs.String("request", "", "идентификатор заявки (перекрывает requestId из файла)")
	fromFlag := fs.String("from", "", "начало периода, YYYY-MM-DD (перекрывает period.from)")
	toFlag := fs.String("to", "", "конец периода, YYYY-MM-DD (перекрывает period.to)")
	applyFlag := fs.Bool("apply", false, "применить изменения (по умолчанию только read-only превью)")
	planHashFlag := fs.String("plan-hash", "", "ожидаемый planHash из превью; при расхождении --apply ничего не записывает")

	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErr("лишние аргументы: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*inputPath) == "" {
		return errUsage(fs, "не задан --input")
	}
	expectedHash := strings.ToLower(strings.TrimSpace(*planHashFlag))
	if expectedHash != "" && !*applyFlag {
		return usageErr("--plan-hash используется только вместе с --apply")
	}
	if *applyFlag && expectedHash == "" {
		return usageErr("для --apply обязателен --plan-hash <sha256> из предварительного отчёта (сначала запустите reconcile без --apply)")
	}

	input, err := readReconcileInput(*inputPath)
	if err != nil {
		return err
	}

	selectedRequest := strings.TrimSpace(input.RequestID)
	if isSet(fs, "request") {
		selectedRequest = strings.TrimSpace(*requestFlag)
	}
	if selectedRequest == "" && len(input.Reimbursements) > 0 {
		return usageErr("для возмещений обязательно укажите заявку через --request или requestId в файле")
	}
	if selectedRequest == "" {
		for _, op := range input.Operations {
			if strings.TrimSpace(op.RequestID) != "" {
				return usageErr("в операциях указаны заявки; выберите конкретную заявку через --request или requestId в файле")
			}
		}
	}

	from := strings.TrimSpace(input.Period.From)
	if isSet(fs, "from") {
		from = strings.TrimSpace(*fromFlag)
	}
	to := strings.TrimSpace(input.Period.To)
	if isSet(fs, "to") {
		to = strings.TrimSpace(*toFlag)
	}
	if from == "" || to == "" {
		return usageErr("не задан период: укажите period.from и period.to (или --from и --to)")
	}
	if err := checkDate(from); err != nil {
		return usageErr("--from: %w", err)
	}
	if err := checkDate(to); err != nil {
		return usageErr("--to: %w", err)
	}
	if from > to {
		return usageErr("начало периода %s позже конца %s", from, to)
	}

	batchCurrency := strings.ToUpper(strings.TrimSpace(input.Currency))
	if batchCurrency != "" {
		if err := checkEnum("currency", batchCurrency, "RUB", "USD", "KZT"); err != nil {
			return err
		}
	}

	s, err := open(*profile)
	if err != nil {
		return err
	}

	payments, err := s.client.Payments(ctx)
	if err != nil {
		return err
	}
	tags, err := s.loadTags(ctx)
	if err != nil {
		return err
	}
	cps, err := s.loadCounterparties(ctx)
	if err != nil {
		return err
	}

	report := buildReconcilePlan(ctx, s, input, reconcilePlanOpts{
		requestID:     selectedRequest,
		from:          from,
		to:            to,
		batchCurrency: batchCurrency,
	}, payments, tags, cps)

	if *applyFlag {
		if len(report.Ambiguities) > 0 {
			return ambiguous("%s", formatAmbiguitiesError(report.Ambiguities))
		}
		if expectedHash != "" && report.PlanHash != expectedHash {
			return classed(exit.Tool, "conflict",
				"план изменился с момента превью (ожидался %s, текущий %s) — запись отменена; перепроверьте read-only отчёт",
				expectedHash, report.PlanHash)
		}
		if err := applyReconcilePlan(ctx, s.client, &report); err != nil {
			code, kind := classify(err)
			if !pr.JSON && report.ApplyResult != nil {
				printPartialApplyStderr(report.ApplyResult)
			}
			return &cliError{code: code, kind: kind, err: err, data: report}
		}
	}

	if pr.JSON {
		return pr.Data(report)
	}
	printReconcileReport(report)
	return nil
}

func readReconcileInput(path string) (ReconcileInput, error) {
	var (
		raw []byte
		err error
	)
	if path == "-" {
		raw, err = io.ReadAll(io.LimitReader(os.Stdin, 32<<20))
	} else {
		raw, err = os.ReadFile(path)
	}
	if err != nil {
		return ReconcileInput{}, usageErr("не удалось прочитать --input %q: %w", path, err)
	}
	var in ReconcileInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return ReconcileInput{}, usageErr("неверный JSON в %q: %w", path, err)
	}
	return in, nil
}

type reconcilePlanOpts struct {
	requestID     string
	from          string
	to            string
	batchCurrency string
}

type existingPayment struct {
	raw      api.Payment
	date     string
	minor    int64
	minorOK  bool
	currency string
	tagIDs   map[string]bool
	cpIDs    map[string]bool
}

type parsedOp struct {
	line        int
	extID       string
	kind        string
	date        string
	postedDate  string
	minor       int64
	currency    string
	description string
	tagID       string
	tagName     string
	cpID        string
	cpName      string
}

type opTupleKey struct {
	date     string
	minor    int64
	currency string
	cpID     string
	tagID    string
}

type currencyTotalsAcc struct {
	purchases         int64
	refunds           int64
	alreadyReimbursed int64
	toMarkPaid        int64
	fxDiff            int64
}

func buildReconcilePlan(
	ctx context.Context,
	s *session,
	input ReconcileInput,
	opts reconcilePlanOpts,
	payments []api.Payment,
	tags *tagIndex,
	cps *cpIndex,
) ReconcileReport {
	report := ReconcileReport{
		Mode:         "dry-run",
		Applied:      false,
		RequestID:    opts.requestID,
		Counterparty: strings.TrimSpace(input.Counterparty),
		Period: ReconcilePeriodReport{
			From: opts.from,
			To:   opts.to,
		},
		Changes: ReconcileChangesReport{
			Creates:  []ReconcileCreateChange{},
			MarkPaid: []ReconcileMarkPaidChange{},
		},
		RequestLines: []ReconcileRequestLine{},
		Reimbursements: ReconcileReimbursementsReport{
			AlreadyReimbursed: []ReconcileReimbursementItem{},
			ToMarkPaid:        []ReconcileReimbursementItem{},
			UntouchedOtherUnpaid: ReconcileUntouchedUnpaid{
				IDs:   []string{},
				Items: []ReconcilePaymentBrief{},
			},
		},
		Duplicates:       []ReconcileDuplicate{},
		Skipped:          []ReconcileSkipped{},
		Ambiguities:      []ReconcileAmbiguity{},
		TotalsByCurrency: []ReconcileCurrencyTotal{},
	}

	existing := indexExistingPayments(payments)

	var (
		batchCPID         string
		batchCPErrReason  string
		batchCPErrMessage string
		batchCPErrUsed    bool
	)
	if batchCPName := strings.TrimSpace(input.Counterparty); batchCPName != "" {
		cp, err := cps.resolve(batchCPName)
		if err != nil {
			batchCPErrReason = counterpartyErrReason(err)
			batchCPErrMessage = err.Error()
		} else {
			batchCPID = cp.ID
			report.Counterparty = cp.Name
		}
	}

	for _, e := range existing {
		if batchCPID != "" && !e.cpIDs[batchCPID] {
			continue
		}
		if e.date == "" {
			continue
		}
		if report.Period.ExistingEarliest == "" || e.date < report.Period.ExistingEarliest {
			report.Period.ExistingEarliest = e.date
		}
		if report.Period.ExistingLatest == "" || e.date > report.Period.ExistingLatest {
			report.Period.ExistingLatest = e.date
		}
		if e.date >= opts.from && e.date <= opts.to {
			report.Period.ExistingCountInPeriod++
		}
	}
	report.Period.OverlapWithExisting = report.Period.ExistingEarliest != "" &&
		report.Period.ExistingEarliest <= opts.to &&
		report.Period.ExistingLatest >= opts.from

	totalsMap := map[string]*currencyTotalsAcc{}
	getAcc := func(cur string) *currencyTotalsAcc {
		acc, ok := totalsMap[cur]
		if !ok {
			acc = &currencyTotalsAcc{}
			totalsMap[cur] = acc
		}
		return acc
	}

	var defaultCur string
	resolveDefaultCurrency := func() string {
		if opts.batchCurrency != "" {
			return opts.batchCurrency
		}
		if defaultCur == "" {
			defaultCur = strings.ToUpper(strings.TrimSpace(s.defaultCurrency(ctx)))
		}
		return defaultCur
	}

	addSkipped := func(item ReconcileSkipped) {
		report.Skipped = append(report.Skipped, item)
	}
	addAmbiguity := func(item ReconcileAmbiguity) {
		report.Ambiguities = append(report.Ambiguities, item)
	}
	addOpTotals := func(op parsedOp) {
		acc := getAcc(op.currency)
		switch op.kind {
		case "purchase":
			acc.purchases += -op.minor
		case "refund":
			acc.refunds += op.minor
		case "fx_diff":
			acc.fxDiff += op.minor
		}
	}

	seenBatchExtID := map[string]int{}
	var candidates []parsedOp
	countedAlreadyReimbursedID := map[string]bool{}
	usedByOp := map[string]bool{}
	matchedByRequest := map[string]bool{}

	for i, op := range input.Operations {
		line := op.Line
		if line <= 0 {
			line = i + 1
		}
		kind := strings.ToLower(strings.TrimSpace(op.Kind))
		if kind == "" {
			kind = "purchase"
		}
		opDate := strings.TrimSpace(op.Date)
		postedDate := strings.TrimSpace(op.PostedDate)
		reqID := strings.TrimSpace(op.RequestID)
		extID := strings.TrimSpace(op.ExternalID)
		reasonNote := strings.TrimSpace(op.Reason)
		rawDesc := firstNonEmpty(strings.TrimSpace(op.Description), strings.TrimSpace(op.Merchant))

		if strings.EqualFold(postedDate, "HOLD") || kind == "hold" {
			addSkipped(ReconcileSkipped{
				Source:      "operation",
				Line:        line,
				ExternalID:  extID,
				Date:        opDate,
				Amount:      strings.TrimSpace(op.Amount),
				Currency:    strings.ToUpper(strings.TrimSpace(op.Currency)),
				Description: rawDesc,
				Reason:      "hold",
				Explanation: firstNonEmpty(reasonNote, "операция в статусе HOLD (не проведена банком)"),
			})
			continue
		}
		if kind == "personal" {
			addSkipped(ReconcileSkipped{
				Source:      "operation",
				Line:        line,
				ExternalID:  extID,
				Date:        opDate,
				Amount:      strings.TrimSpace(op.Amount),
				Currency:    strings.ToUpper(strings.TrimSpace(op.Currency)),
				Description: rawDesc,
				Reason:      "personal",
				Explanation: firstNonEmpty(reasonNote, "личная операция, исключена из сверки"),
			})
			continue
		}
		if kind == "excluded" {
			addSkipped(ReconcileSkipped{
				Source:      "operation",
				Line:        line,
				ExternalID:  extID,
				Date:        opDate,
				Amount:      strings.TrimSpace(op.Amount),
				Currency:    strings.ToUpper(strings.TrimSpace(op.Currency)),
				Description: rawDesc,
				Reason:      "excluded",
				Explanation: firstNonEmpty(reasonNote, "операция исключена из сверки"),
			})
			continue
		}

		if opDate == "" || checkDate(opDate) != nil {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         line,
				ExternalID:   extID,
				Date:         opDate,
				Amount:       strings.TrimSpace(op.Amount),
				Currency:     strings.ToUpper(strings.TrimSpace(op.Currency)),
				Description:  rawDesc,
				Reason:       "invalid_date",
				Details:      fmt.Sprintf("некорректная дата операции %q", opDate),
				ActionNeeded: "укажите дату в формате YYYY-MM-DD",
			})
			continue
		}
		if postedDate != "" && checkDate(postedDate) != nil {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         line,
				ExternalID:   extID,
				Date:         opDate,
				Amount:       strings.TrimSpace(op.Amount),
				Currency:     strings.ToUpper(strings.TrimSpace(op.Currency)),
				Description:  rawDesc,
				Reason:       "invalid_date",
				Details:      fmt.Sprintf("некорректная дата проведения %q", postedDate),
				ActionNeeded: "укажите postedDate в формате YYYY-MM-DD или HOLD",
			})
			continue
		}
		if opDate < opts.from || opDate > opts.to {
			expl := fmt.Sprintf("дата %s вне периода %s — %s", opDate, opts.from, opts.to)
			if reasonNote != "" {
				expl += " (" + reasonNote + ")"
			}
			addSkipped(ReconcileSkipped{
				Source:      "operation",
				Line:        line,
				ExternalID:  extID,
				Date:        opDate,
				Amount:      strings.TrimSpace(op.Amount),
				Currency:    strings.ToUpper(strings.TrimSpace(op.Currency)),
				Description: rawDesc,
				Reason:      "out_of_period",
				Explanation: expl,
			})
			continue
		}

		if opts.requestID != "" {
			if reqID != "" && reqID != opts.requestID {
				expl := fmt.Sprintf("относится к заявке %s (выбрана %s), не изменяется", reqID, opts.requestID)
				if reasonNote != "" {
					expl += " (" + reasonNote + ")"
				}
				addSkipped(ReconcileSkipped{
					Source:      "operation",
					Line:        line,
					ExternalID:  extID,
					Date:        opDate,
					Amount:      strings.TrimSpace(op.Amount),
					Currency:    strings.ToUpper(strings.TrimSpace(op.Currency)),
					Description: rawDesc,
					Reason:      "other_request",
					Explanation: expl,
				})
				continue
			}
			if reqID == "" {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "operation",
					Line:         line,
					ExternalID:   extID,
					Date:         opDate,
					Amount:       strings.TrimSpace(op.Amount),
					Currency:     strings.ToUpper(strings.TrimSpace(op.Currency)),
					Description:  rawDesc,
					Reason:       "missing_request",
					Details:      fmt.Sprintf("не указан requestId при выбранной заявке %s", opts.requestID),
					ActionNeeded: fmt.Sprintf("укажите requestId (%s или идентификатор другой заявки)", opts.requestID),
				})
				continue
			}
		}

		if kind == "unknown" || kind == "ambiguous" {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         line,
				ExternalID:   extID,
				Date:         opDate,
				Amount:       strings.TrimSpace(op.Amount),
				Currency:     strings.ToUpper(strings.TrimSpace(op.Currency)),
				Description:  rawDesc,
				Reason:       "ambiguous_classification",
				Details:      firstNonEmpty(reasonNote, fmt.Sprintf("классификация операции не определена (%s)", kind)),
				ActionNeeded: "уточните kind: purchase, refund, fx_diff, reimbursed, personal или excluded",
			})
			continue
		}
		if kind != "purchase" && kind != "refund" && kind != "fx_diff" && kind != "reimbursed" {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         line,
				ExternalID:   extID,
				Date:         opDate,
				Amount:       strings.TrimSpace(op.Amount),
				Currency:     strings.ToUpper(strings.TrimSpace(op.Currency)),
				Description:  rawDesc,
				Reason:       "unknown_kind",
				Details:      fmt.Sprintf("неизвестный тип операции %q", op.Kind),
				ActionNeeded: "укажите допустимый kind: purchase, refund, fx_diff, reimbursed, hold, personal, excluded",
			})
			continue
		}

		minor, err := parseMinorUnits(op.Amount, false)
		if err != nil {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         line,
				ExternalID:   extID,
				Date:         opDate,
				Amount:       strings.TrimSpace(op.Amount),
				Currency:     strings.ToUpper(strings.TrimSpace(op.Currency)),
				Description:  rawDesc,
				Reason:       "invalid_amount",
				Details:      err.Error(),
				ActionNeeded: "укажите точную десятичную сумму (не более 2 знаков после точки)",
			})
			continue
		}

		cur := strings.ToUpper(strings.TrimSpace(op.Currency))
		if cur == "" {
			cur = resolveDefaultCurrency()
		}
		if !isSupportedCurrency(cur) {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         line,
				ExternalID:   extID,
				Date:         opDate,
				Amount:       formatMinorUnits(minor),
				Currency:     cur,
				Description:  rawDesc,
				Reason:       "invalid_currency",
				Details:      fmt.Sprintf("неподдерживаемая валюта %q", cur),
				ActionNeeded: "укажите валюту RUB, USD или KZT",
			})
			continue
		}

		if kind == "reimbursed" {
			if minor >= 0 {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "operation",
					Line:         line,
					ExternalID:   extID,
					Date:         opDate,
					Amount:       formatMinorUnits(minor),
					Currency:     cur,
					Description:  rawDesc,
					Reason:       "sign_mismatch",
					Details:      signMismatchDetails(kind, minor),
					ActionNeeded: "проверьте знак суммы или тип операции kind",
				})
				continue
			}
			amtStr := formatMinorUnits(minor)
			var expectedCPID, expectedCPName string
			if opCPQuery := strings.TrimSpace(op.Counterparty); opCPQuery != "" {
				cpObj, err := cps.resolve(opCPQuery)
				if err != nil {
					addAmbiguity(ReconcileAmbiguity{
						Source:       "operation",
						Line:         line,
						ExternalID:   extID,
						Date:         opDate,
						Amount:       amtStr,
						Currency:     cur,
						Description:  rawDesc,
						Reason:       counterpartyErrReason(err),
						Details:      err.Error(),
						ActionNeeded: "укажите точное имя существующего контрагента",
					})
					continue
				}
				expectedCPID, expectedCPName = cpObj.ID, cpObj.Name
			} else if strings.TrimSpace(input.Counterparty) != "" {
				if batchCPErrReason != "" {
					batchCPErrUsed = true
					addAmbiguity(ReconcileAmbiguity{
						Source:       "operation",
						Line:         line,
						ExternalID:   extID,
						Date:         opDate,
						Amount:       amtStr,
						Currency:     cur,
						Description:  rawDesc,
						Reason:       batchCPErrReason,
						Details:      batchCPErrMessage,
						ActionNeeded: "укажите точное имя существующего контрагента",
					})
					continue
				}
				expectedCPID, expectedCPName = batchCPID, report.Counterparty
			}
			if extID != "" {
				key := strings.ToLower(extID)
				if firstLine, dup := seenBatchExtID[key]; dup {
					expl := fmt.Sprintf("повтор externalId %s во входном файле (уже в строке #%d)", extID, firstLine)
					addSkipped(ReconcileSkipped{
						Source:      "operation",
						Line:        line,
						ExternalID:  extID,
						Date:        opDate,
						Amount:      amtStr,
						Currency:    cur,
						Description: rawDesc,
						Reason:      "duplicate_in_batch",
						Explanation: expl,
					})
					report.Duplicates = append(report.Duplicates, ReconcileDuplicate{
						Source:          "batch",
						ItemSource:      "operation",
						Line:            line,
						ExternalID:      extID,
						Date:            opDate,
						Amount:          amtStr,
						Currency:        cur,
						Description:     rawDesc,
						DuplicateOfLine: firstLine,
						Reason:          "duplicate_in_batch",
					})
					continue
				}
				seenBatchExtID[key] = line
			}
			var matchedExistingID string
			alreadyCounted := false
			if extID != "" {
				var extMatches []existingPayment
				for _, e := range existing {
					if usedByOp[e.raw.ID] {
						continue
					}
					if containsExternalID(deref(e.raw.Description), extID) || containsExternalID(deref(e.raw.Details), extID) {
						extMatches = append(extMatches, e)
					}
				}
				if len(extMatches) > 1 {
					ids := make([]string, len(extMatches))
					for j, m := range extMatches {
						ids[j] = m.raw.ID
					}
					addAmbiguity(ReconcileAmbiguity{
						Source:       "operation",
						Line:         line,
						ExternalID:   extID,
						Date:         opDate,
						Amount:       amtStr,
						Currency:     cur,
						Description:  rawDesc,
						Reason:       "multiple_existing_matches",
						Details:      fmt.Sprintf("externalId %s найден сразу в %d существующих платежах", extID, len(extMatches)),
						CandidateIDs: ids,
						ActionNeeded: "устраните дубликаты в базе или уточните сопоставление",
					})
					continue
				}
				if len(extMatches) == 1 {
					m := extMatches[0]
					if m.raw.Status != "paid" {
						addAmbiguity(ReconcileAmbiguity{
							Source:       "operation",
							Line:         line,
							ExternalID:   extID,
							Date:         opDate,
							Amount:       amtStr,
							Currency:     cur,
							Description:  rawDesc,
							Reason:       "status_mismatch",
							Details:      fmt.Sprintf("платёж %s совпал по externalId %s, но имеет статус %q вместо paid", shortID(m.raw.ID), extID, m.raw.Status),
							CandidateIDs: []string{m.raw.ID},
							ActionNeeded: "проверьте статус платежа в базе или скорректируйте kind операции",
						})
						continue
					}
					if !m.minorOK || m.minor != minor || m.currency != cur {
						addAmbiguity(ReconcileAmbiguity{
							Source:       "operation",
							Line:         line,
							ExternalID:   extID,
							Date:         opDate,
							Amount:       amtStr,
							Currency:     cur,
							Description:  rawDesc,
							Reason:       "external_id_mismatch",
							Details:      fmt.Sprintf("платёж %s совпал по externalId %s, но отличается сумма/валюта: в базе %s %s, во входе %s %s", shortID(m.raw.ID), extID, m.raw.Amount, m.currency, amtStr, cur),
							CandidateIDs: []string{m.raw.ID},
							ActionNeeded: "проверьте сумму/валюту или externalId операции",
						})
						continue
					}
					if expectedCPID != "" && !matchPaymentCounterparty(m, expectedCPID) {
						addAmbiguity(ReconcileAmbiguity{
							Source:       "operation",
							Line:         line,
							ExternalID:   extID,
							Date:         opDate,
							Amount:       amtStr,
							Currency:     cur,
							Description:  rawDesc,
							Reason:       "counterparty_mismatch",
							Details:      fmt.Sprintf("платёж %s совпал по externalId %s, но не относится к контрагенту %s", shortID(m.raw.ID), extID, expectedCPName),
							CandidateIDs: []string{m.raw.ID},
							ActionNeeded: "проверьте контрагента или externalId операции",
						})
						continue
					}
					matchedExistingID = m.raw.ID
					usedByOp[matchedExistingID] = true
					alreadyCounted = countedAlreadyReimbursedID[matchedExistingID]
					countedAlreadyReimbursedID[matchedExistingID] = true
					matchedByRequest[matchedExistingID] = true
				}
			}
			expl := firstNonEmpty(reasonNote, "операция помечена как уже возмещённая; не создаётся и не входит в к возмещению")
			addSkipped(ReconcileSkipped{
				Source:      "operation",
				Line:        line,
				ExternalID:  extID,
				Date:        opDate,
				Amount:      amtStr,
				Currency:    cur,
				Description: rawDesc,
				Reason:      "already_reimbursed",
				Explanation: expl,
			})
			report.RequestLines = append(report.RequestLines, ReconcileRequestLine{
				Line:              line,
				ExternalID:        extID,
				Kind:              kind,
				State:             "already_reimbursed",
				Date:              opDate,
				Amount:            amtStr,
				Currency:          cur,
				Description:       rawDesc,
				Tag:               strings.TrimSpace(op.Tag),
				Counterparty:      firstNonEmpty(expectedCPName, strings.TrimSpace(op.Counterparty), report.Counterparty),
				ExistingPaymentID: matchedExistingID,
			})
			if !alreadyCounted {
				report.Reimbursements.AlreadyReimbursed = append(report.Reimbursements.AlreadyReimbursed, ReconcileReimbursementItem{
					Source:      "operation",
					Line:        line,
					PaymentID:   matchedExistingID,
					ExternalID:  extID,
					Date:        opDate,
					Amount:      amtStr,
					Currency:    cur,
					Description: rawDesc,
					Status:      "paid",
					Reason:      expl,
				})
				getAcc(cur).alreadyReimbursed += -minor
			}
			continue
		}

		if (kind == "purchase" && minor >= 0) ||
			(kind == "refund" && minor <= 0) ||
			(kind == "fx_diff" && minor == 0) {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         line,
				ExternalID:   extID,
				Date:         opDate,
				Amount:       formatMinorUnits(minor),
				Currency:     cur,
				Description:  rawDesc,
				Reason:       "sign_mismatch",
				Details:      signMismatchDetails(kind, minor),
				ActionNeeded: "проверьте знак суммы или тип операции kind",
			})
			continue
		}

		tagQuery := strings.TrimSpace(op.Tag)
		if tagQuery == "" {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         line,
				ExternalID:   extID,
				Date:         opDate,
				Amount:       formatMinorUnits(minor),
				Currency:     cur,
				Description:  rawDesc,
				Reason:       "missing_tag",
				Details:      fmt.Sprintf("для операции %s не указан тег", kind),
				ActionNeeded: "укажите существующий тег в поле tag",
			})
			continue
		}
		tagObj, err := tags.resolve(tagQuery)
		if err != nil {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         line,
				ExternalID:   extID,
				Date:         opDate,
				Amount:       formatMinorUnits(minor),
				Currency:     cur,
				Description:  rawDesc,
				Reason:       tagErrReason(err),
				Details:      err.Error(),
				ActionNeeded: "укажите точное имя существующего тега",
			})
			continue
		}

		var cpID, cpName string
		opCPQuery := strings.TrimSpace(op.Counterparty)
		if opCPQuery != "" {
			cpObj, err := cps.resolve(opCPQuery)
			if err != nil {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "operation",
					Line:         line,
					ExternalID:   extID,
					Date:         opDate,
					Amount:       formatMinorUnits(minor),
					Currency:     cur,
					Description:  rawDesc,
					Reason:       counterpartyErrReason(err),
					Details:      err.Error(),
					ActionNeeded: "укажите точное имя существующего контрагента",
				})
				continue
			}
			cpID, cpName = cpObj.ID, cpObj.Name
		} else if strings.TrimSpace(input.Counterparty) != "" {
			if batchCPErrReason != "" {
				batchCPErrUsed = true
				addAmbiguity(ReconcileAmbiguity{
					Source:       "operation",
					Line:         line,
					ExternalID:   extID,
					Date:         opDate,
					Amount:       formatMinorUnits(minor),
					Currency:     cur,
					Description:  rawDesc,
					Reason:       batchCPErrReason,
					Details:      batchCPErrMessage,
					ActionNeeded: "укажите точное имя существующего контрагента",
				})
				continue
			}
			cpID, cpName = batchCPID, report.Counterparty
		}

		desc := buildOperationDescription(op, kind, extID)

		if extID != "" {
			key := strings.ToLower(extID)
			if firstLine, dup := seenBatchExtID[key]; dup {
				expl := fmt.Sprintf("повтор externalId %s во входном файле (уже в строке #%d)", extID, firstLine)
				addSkipped(ReconcileSkipped{
					Source:      "operation",
					Line:        line,
					ExternalID:  extID,
					Date:        opDate,
					Amount:      formatMinorUnits(minor),
					Currency:    cur,
					Description: desc,
					Reason:      "duplicate_in_batch",
					Explanation: expl,
				})
				report.Duplicates = append(report.Duplicates, ReconcileDuplicate{
					Source:          "batch",
					ItemSource:      "operation",
					Line:            line,
					ExternalID:      extID,
					Date:            opDate,
					Amount:          formatMinorUnits(minor),
					Currency:        cur,
					Description:     desc,
					DuplicateOfLine: firstLine,
					Reason:          "duplicate_in_batch",
				})
				continue
			}
			seenBatchExtID[key] = line
		}

		candidates = append(candidates, parsedOp{
			line:        line,
			extID:       extID,
			kind:        kind,
			date:        opDate,
			postedDate:  postedDate,
			minor:       minor,
			currency:    cur,
			description: desc,
			tagID:       tagObj.ID,
			tagName:     tags.path(tagObj),
			cpID:        cpID,
			cpName:      cpName,
		})
	}

	batchGroups := map[opTupleKey][]int{}
	for idx, op := range candidates {
		k := opTupleKey{date: op.date, minor: op.minor, currency: op.currency, cpID: op.cpID, tagID: op.tagID}
		batchGroups[k] = append(batchGroups[k], idx)
	}
	ambiguousBatchIdx := map[int]bool{}
	for idx, op := range candidates {
		k := opTupleKey{date: op.date, minor: op.minor, currency: op.currency, cpID: op.cpID, tagID: op.tagID}
		groupIdxs := batchGroups[k]
		if len(groupIdxs) < 2 {
			continue
		}
		allHaveExtID := true
		for _, gi := range groupIdxs {
			if candidates[gi].extID == "" {
				allHaveExtID = false
				break
			}
		}
		if allHaveExtID {
			continue
		}
		ambiguousBatchIdx[idx] = true
		var lines []string
		for _, gi := range groupIdxs {
			lines = append(lines, fmt.Sprintf("#%d", candidates[gi].line))
		}
		addAmbiguity(ReconcileAmbiguity{
			Source:       "operation",
			Line:         op.line,
			ExternalID:   op.extID,
			Date:         op.date,
			Amount:       formatMinorUnits(op.minor),
			Currency:     op.currency,
			Description:  op.description,
			Reason:       "possible_batch_duplicate",
			Details:      fmt.Sprintf("совпадающие операции в строках %s без уникальных externalId", strings.Join(lines, ", ")),
			ActionNeeded: "добавьте уникальные externalId для каждой операции или удалите дубликат из входа",
		})
	}

	var unmatchedForTuple []parsedOp
	for idx, op := range candidates {
		if ambiguousBatchIdx[idx] {
			continue
		}
		if op.extID == "" {
			unmatchedForTuple = append(unmatchedForTuple, op)
			continue
		}
		var matches []existingPayment
		for _, e := range existing {
			if usedByOp[e.raw.ID] {
				continue
			}
			if containsExternalID(deref(e.raw.Description), op.extID) || containsExternalID(deref(e.raw.Details), op.extID) {
				matches = append(matches, e)
			}
		}
		switch len(matches) {
		case 0:
			unmatchedForTuple = append(unmatchedForTuple, op)
		case 1:
			m := matches[0]
			if !m.minorOK || m.minor != op.minor || m.currency != op.currency {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "operation",
					Line:         op.line,
					ExternalID:   op.extID,
					Date:         op.date,
					Amount:       formatMinorUnits(op.minor),
					Currency:     op.currency,
					Description:  op.description,
					Reason:       "external_id_mismatch",
					Details:      fmt.Sprintf("платёж %s совпал по externalId %s, но отличается сумма/валюта: в базе %s %s, во входе %s %s", shortID(m.raw.ID), op.extID, m.raw.Amount, m.currency, formatMinorUnits(op.minor), op.currency),
					CandidateIDs: []string{m.raw.ID},
					ActionNeeded: "проверьте сумму/валюту или externalId операции",
				})
				continue
			}
			if !matchPaymentCounterparty(m, op.cpID) {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "operation",
					Line:         op.line,
					ExternalID:   op.extID,
					Date:         op.date,
					Amount:       formatMinorUnits(op.minor),
					Currency:     op.currency,
					Description:  op.description,
					Reason:       "counterparty_mismatch",
					Details:      fmt.Sprintf("платёж %s совпал по externalId %s, но отличается контрагент", shortID(m.raw.ID), op.extID),
					CandidateIDs: []string{m.raw.ID},
					ActionNeeded: "проверьте контрагента или externalId операции",
				})
				continue
			}
			usedByOp[m.raw.ID] = true
			matchedByRequest[m.raw.ID] = true
			recordMatchedOperation(&report, op, m, getAcc, countedAlreadyReimbursedID, addOpTotals)
		default:
			var ids []string
			for _, m := range matches {
				ids = append(ids, m.raw.ID)
			}
			addAmbiguity(ReconcileAmbiguity{
				Source:       "operation",
				Line:         op.line,
				ExternalID:   op.extID,
				Date:         op.date,
				Amount:       formatMinorUnits(op.minor),
				Currency:     op.currency,
				Description:  op.description,
				Reason:       "multiple_existing_matches",
				Details:      fmt.Sprintf("externalId %s найден сразу в %d существующих платежах", op.extID, len(matches)),
				CandidateIDs: ids,
				ActionNeeded: "устраните дубликаты в базе или уточните сопоставление",
			})
		}
	}

	var tupleOrder []opTupleKey
	tupleGroups := map[opTupleKey][]parsedOp{}
	for _, op := range unmatchedForTuple {
		k := opTupleKey{date: op.date, minor: op.minor, currency: op.currency, cpID: op.cpID, tagID: op.tagID}
		if _, exists := tupleGroups[k]; !exists {
			tupleOrder = append(tupleOrder, k)
		}
		tupleGroups[k] = append(tupleGroups[k], op)
	}

	for _, k := range tupleOrder {
		group := tupleGroups[k]
		validDates := map[string]bool{k.date: true}
		for _, op := range group {
			if op.postedDate != "" {
				validDates[op.postedDate] = true
			}
		}

		var matches []existingPayment
		for _, e := range existing {
			if usedByOp[e.raw.ID] || !e.minorOK {
				continue
			}
			if e.minor != k.minor || e.currency != k.currency || !validDates[e.date] {
				continue
			}
			if !matchPaymentCounterparty(e, k.cpID) || !matchPaymentTag(e, k.tagID) {
				continue
			}
			matches = append(matches, e)
		}

		switch {
		case len(matches) == 0:
			for _, op := range group {
				near := findNearDuplicates(existing, usedByOp, op)
				if len(near) > 0 {
					var ids []string
					for _, n := range near {
						ids = append(ids, n.raw.ID)
					}
					addAmbiguity(ReconcileAmbiguity{
						Source:       "operation",
						Line:         op.line,
						ExternalID:   op.extID,
						Date:         op.date,
						Amount:       formatMinorUnits(op.minor),
						Currency:     op.currency,
						Description:  op.description,
						Reason:       "near_duplicate",
						Details:      fmt.Sprintf("найден похожий платёж в базе с теми же датой/суммой/валютой/контрагентом, но другим тегом (%d шт.)", len(near)),
						CandidateIDs: ids,
						ActionNeeded: "проверьте, не дубликат ли это существующего платежа; при необходимости поправьте тег или исключите строку",
					})
					continue
				}

				amtStr := formatMinorUnits(op.minor)
				reqLineIdx := len(report.RequestLines)
				report.RequestLines = append(report.RequestLines, ReconcileRequestLine{
					Line:         op.line,
					ExternalID:   op.extID,
					Kind:         op.kind,
					State:        "planned_create",
					Date:         op.date,
					Amount:       amtStr,
					Currency:     op.currency,
					Description:  op.description,
					Tag:          op.tagName,
					Counterparty: op.cpName,
				})
				report.Changes.Creates = append(report.Changes.Creates, ReconcileCreateChange{
					Line:           op.line,
					ExternalID:     op.extID,
					Kind:           op.kind,
					Date:           op.date,
					Amount:         amtStr,
					Currency:       op.currency,
					Description:    op.description,
					Tag:            op.tagName,
					TagID:          op.tagID,
					Counterparty:   op.cpName,
					CounterpartyID: op.cpID,
					Status:         "unpaid",
					requestLineIdx: reqLineIdx,
				})
				addOpTotals(op)
			}

		case len(matches) == len(group):
			for i, op := range group {
				m := matches[i]
				usedByOp[m.raw.ID] = true
				matchedByRequest[m.raw.ID] = true
				recordMatchedOperation(&report, op, m, getAcc, countedAlreadyReimbursedID, addOpTotals)
			}

		default:
			reason := "partial_existing_matches"
			if len(matches) > len(group) {
				reason = "multiple_existing_matches"
			}
			var ids []string
			for _, m := range matches {
				ids = append(ids, m.raw.ID)
			}
			for _, op := range group {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "operation",
					Line:         op.line,
					ExternalID:   op.extID,
					Date:         op.date,
					Amount:       formatMinorUnits(op.minor),
					Currency:     op.currency,
					Description:  op.description,
					Reason:       reason,
					Details:      fmt.Sprintf("для группы из %d операций найдено %d совпадений в базе", len(group), len(matches)),
					CandidateIDs: ids,
					ActionNeeded: "добавьте externalId или проверьте существующие платежи в базе",
				})
			}
		}
	}

	seenReimbPaymentID := map[string]int{}
	for i, rb := range input.Reimbursements {
		line := rb.Line
		if line <= 0 {
			line = i + 1
		}
		reqID := strings.TrimSpace(rb.RequestID)
		payQuery := strings.TrimSpace(rb.PaymentID)
		extID := strings.TrimSpace(rb.ExternalID)
		rbDate := strings.TrimSpace(rb.Date)
		rbAmtRaw := strings.TrimSpace(rb.Amount)
		rbCur := strings.ToUpper(strings.TrimSpace(rb.Currency))
		rbDesc := strings.TrimSpace(rb.Description)
		reasonNote := strings.TrimSpace(rb.Reason)

		if opts.requestID != "" {
			if reqID != "" && reqID != opts.requestID {
				expl := fmt.Sprintf("возмещение относится к заявке %s (выбрана %s), не изменяется", reqID, opts.requestID)
				if reasonNote != "" {
					expl += " (" + reasonNote + ")"
				}
				addSkipped(ReconcileSkipped{
					Source:      "reimbursement",
					Line:        line,
					ExternalID:  extID,
					Date:        rbDate,
					Amount:      rbAmtRaw,
					Currency:    rbCur,
					Description: rbDesc,
					Reason:      "other_request",
					Explanation: expl,
				})
				continue
			}
			if reqID == "" {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "reimbursement",
					Line:         line,
					ExternalID:   extID,
					Date:         rbDate,
					Amount:       rbAmtRaw,
					Currency:     rbCur,
					Description:  rbDesc,
					Reason:       "missing_request",
					Details:      fmt.Sprintf("не указан requestId для строки возмещения при выбранной заявке %s", opts.requestID),
					ActionNeeded: fmt.Sprintf("укажите requestId (%s или идентификатор другой заявки)", opts.requestID),
				})
				continue
			}
		}

		var (
			hasAmount bool
			rbMinor   int64
		)
		if rbAmtRaw != "" {
			m, err := parseMinorUnits(rbAmtRaw, false)
			if err != nil {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "reimbursement",
					Line:         line,
					ExternalID:   extID,
					Date:         rbDate,
					Amount:       rbAmtRaw,
					Currency:     rbCur,
					Description:  rbDesc,
					Reason:       "invalid_amount",
					Details:      err.Error(),
					ActionNeeded: "укажите точную сумму возмещения (не более 2 знаков после точки)",
				})
				continue
			}
			hasAmount, rbMinor = true, m
		}
		if rbCur != "" && !isSupportedCurrency(rbCur) {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         line,
				ExternalID:   extID,
				Date:         rbDate,
				Amount:       rbAmtRaw,
				Currency:     rbCur,
				Description:  rbDesc,
				Reason:       "invalid_currency",
				Details:      fmt.Sprintf("неподдерживаемая валюта %q", rbCur),
				ActionNeeded: "укажите валюту RUB, USD или KZT",
			})
			continue
		}
		if rbDate != "" && checkDate(rbDate) != nil {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         line,
				ExternalID:   extID,
				Date:         rbDate,
				Amount:       rbAmtRaw,
				Currency:     rbCur,
				Description:  rbDesc,
				Reason:       "invalid_date",
				Details:      fmt.Sprintf("некорректная дата %q", rbDate),
				ActionNeeded: "укажите дату в формате YYYY-MM-DD",
			})
			continue
		}

		var rbTagID, rbTagName string
		if tagQ := strings.TrimSpace(rb.Tag); tagQ != "" {
			tObj, err := tags.resolve(tagQ)
			if err != nil {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "reimbursement",
					Line:         line,
					ExternalID:   extID,
					Date:         rbDate,
					Amount:       rbAmtRaw,
					Currency:     rbCur,
					Description:  rbDesc,
					Reason:       tagErrReason(err),
					Details:      err.Error(),
					ActionNeeded: "укажите точное имя существующего тега",
				})
				continue
			}
			rbTagID, rbTagName = tObj.ID, tags.path(tObj)
		}

		var rbCPID, rbCPName string
		if cpQ := strings.TrimSpace(rb.Counterparty); cpQ != "" {
			cObj, err := cps.resolve(cpQ)
			if err != nil {
				addAmbiguity(ReconcileAmbiguity{
					Source:       "reimbursement",
					Line:         line,
					ExternalID:   extID,
					Date:         rbDate,
					Amount:       rbAmtRaw,
					Currency:     rbCur,
					Description:  rbDesc,
					Reason:       counterpartyErrReason(err),
					Details:      err.Error(),
					ActionNeeded: "укажите точное имя существующего контрагента",
				})
				continue
			}
			rbCPID, rbCPName = cObj.ID, cObj.Name
		} else if payQuery == "" && strings.TrimSpace(input.Counterparty) != "" {
			if batchCPErrReason != "" {
				batchCPErrUsed = true
				addAmbiguity(ReconcileAmbiguity{
					Source:       "reimbursement",
					Line:         line,
					ExternalID:   extID,
					Date:         rbDate,
					Amount:       rbAmtRaw,
					Currency:     rbCur,
					Description:  rbDesc,
					Reason:       batchCPErrReason,
					Details:      batchCPErrMessage,
					ActionNeeded: "укажите точное имя существующего контрагента",
				})
				continue
			}
			rbCPID, rbCPName = batchCPID, report.Counterparty
		}

		matched, amb := resolveReimbursementPayment(existing, rbResolveInput{
			line:          line,
			paymentID:     payQuery,
			extID:         extID,
			date:          rbDate,
			hasAmount:     hasAmount,
			minor:         rbMinor,
			currency:      rbCur,
			defaultCur:    resolveDefaultCurrency,
			cpID:          rbCPID,
			tagID:         rbTagID,
			description:   rbDesc,
			amountDisplay: rbAmtRaw,
		})
		if amb != nil {
			addAmbiguity(*amb)
			continue
		}

		matchedAmtStr := matched.raw.Amount
		if matched.minorOK {
			matchedAmtStr = formatMinorUnits(matched.minor)
		}
		matchedDesc := firstNonEmpty(strings.TrimSpace(deref(matched.raw.Description)), rbDesc)

		if matched.date < opts.from || matched.date > opts.to {
			expl := fmt.Sprintf("платёж %s (%s) вне периода %s — %s", shortID(matched.raw.ID), matched.date, opts.from, opts.to)
			if reasonNote != "" {
				expl += " (" + reasonNote + ")"
			}
			addSkipped(ReconcileSkipped{
				Source:      "reimbursement",
				Line:        line,
				ExternalID:  extID,
				Date:        matched.date,
				Amount:      matchedAmtStr,
				Currency:    matched.currency,
				Description: matchedDesc,
				Reason:      "out_of_period",
				Explanation: expl,
			})
			continue
		}

		if (batchCPID != "" && !matched.cpIDs[batchCPID]) || (rbCPID != "" && !matched.cpIDs[rbCPID]) {
			wantCP := report.Counterparty
			if rbCPID != "" && !matched.cpIDs[rbCPID] {
				wantCP = rbCPName
			}
			addAmbiguity(ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         line,
				ExternalID:   extID,
				Date:         matched.date,
				Amount:       matchedAmtStr,
				Currency:     matched.currency,
				Description:  matchedDesc,
				Reason:       "counterparty_mismatch",
				Details:      fmt.Sprintf("платёж %s не относится к контрагенту %s", shortID(matched.raw.ID), wantCP),
				CandidateIDs: []string{matched.raw.ID},
				ActionNeeded: "проверьте paymentId или контрагента строки возмещения",
			})
			continue
		}

		if rbTagID != "" && !matched.tagIDs[rbTagID] {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         line,
				ExternalID:   extID,
				Date:         matched.date,
				Amount:       matchedAmtStr,
				Currency:     matched.currency,
				Description:  matchedDesc,
				Reason:       "tag_mismatch",
				Details:      fmt.Sprintf("платёж %s не имеет тега %s", shortID(matched.raw.ID), rbTagName),
				CandidateIDs: []string{matched.raw.ID},
				ActionNeeded: "проверьте paymentId или тег строки возмещения",
			})
			continue
		}

		if (hasAmount && (!matched.minorOK || matched.minor != rbMinor)) ||
			(rbCur != "" && matched.currency != rbCur) {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         line,
				ExternalID:   extID,
				Date:         matched.date,
				Amount:       rbAmtRaw,
				Currency:     firstNonEmpty(rbCur, matched.currency),
				Description:  matchedDesc,
				Reason:       "amount_mismatch",
				Details:      fmt.Sprintf("платёж %s в базе: %s %s; в строке возмещения: %s %s", shortID(matched.raw.ID), matchedAmtStr, matched.currency, firstNonEmpty(rbAmtRaw, matchedAmtStr), firstNonEmpty(rbCur, matched.currency)),
				CandidateIDs: []string{matched.raw.ID},
				ActionNeeded: "проверьте сумму/валюту или paymentId возмещения",
			})
			continue
		}

		if firstLine, dup := seenReimbPaymentID[matched.raw.ID]; dup {
			expl := fmt.Sprintf("повтор целевого платежа %s в reimbursements (уже в строке #%d)", shortID(matched.raw.ID), firstLine)
			addSkipped(ReconcileSkipped{
				Source:      "reimbursement",
				Line:        line,
				ExternalID:  extID,
				Date:        matched.date,
				Amount:      matchedAmtStr,
				Currency:    matched.currency,
				Description: matchedDesc,
				Reason:      "duplicate_in_batch",
				Explanation: expl,
			})
			report.Duplicates = append(report.Duplicates, ReconcileDuplicate{
				Source:            "batch",
				ItemSource:        "reimbursement",
				Line:              line,
				ExternalID:        extID,
				Date:              matched.date,
				Amount:            matchedAmtStr,
				Currency:          matched.currency,
				Description:       matchedDesc,
				ExistingPaymentID: matched.raw.ID,
				DuplicateOfLine:   firstLine,
				Reason:            "duplicate_in_batch",
			})
			continue
		}
		seenReimbPaymentID[matched.raw.ID] = line
		matchedByRequest[matched.raw.ID] = true

		if matched.raw.Status == "paid" {
			expl := fmt.Sprintf("платёж %s уже имеет статус paid", shortID(matched.raw.ID))
			if reasonNote != "" {
				expl += " (" + reasonNote + ")"
			}
			addSkipped(ReconcileSkipped{
				Source:      "reimbursement",
				Line:        line,
				ExternalID:  extID,
				Date:        matched.date,
				Amount:      matchedAmtStr,
				Currency:    matched.currency,
				Description: matchedDesc,
				Reason:      "already_reimbursed",
				Explanation: expl,
			})
			if !countedAlreadyReimbursedID[matched.raw.ID] {
				countedAlreadyReimbursedID[matched.raw.ID] = true
				report.Reimbursements.AlreadyReimbursed = append(report.Reimbursements.AlreadyReimbursed, ReconcileReimbursementItem{
					Source:      "reimbursement",
					Line:        line,
					PaymentID:   matched.raw.ID,
					ExternalID:  extID,
					Date:        matched.date,
					Amount:      matchedAmtStr,
					Currency:    matched.currency,
					Description: matchedDesc,
					Status:      "paid",
					Reason:      expl,
				})
				if matched.minorOK {
					getAcc(matched.currency).alreadyReimbursed += -matched.minor
				}
			}
			continue
		}

		if usedByOp[matched.raw.ID] {
			addAmbiguity(ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         line,
				ExternalID:   extID,
				Date:         matched.date,
				Amount:       matchedAmtStr,
				Currency:     matched.currency,
				Description:  matchedDesc,
				Reason:       "operation_and_reimbursement_conflict",
				Details:      fmt.Sprintf("платёж %s одновременно присутствует в operations (как неоплаченный к возмещению) и в reimbursements (к отметке paid)", shortID(matched.raw.ID)),
				CandidateIDs: []string{matched.raw.ID},
				ActionNeeded: "разделите создание строк заявки и закрытие оплат после возмещения на разные запуски или уберите дублирующую строку из reimbursements/operations",
			})
			continue
		}

		report.Changes.MarkPaid = append(report.Changes.MarkPaid, ReconcileMarkPaidChange{
			Line:        line,
			PaymentID:   matched.raw.ID,
			Date:        matched.date,
			Amount:      matchedAmtStr,
			Currency:    matched.currency,
			Description: matchedDesc,
			FromStatus:  matched.raw.Status,
			ToStatus:    "paid",
		})
		report.Reimbursements.ToMarkPaid = append(report.Reimbursements.ToMarkPaid, ReconcileReimbursementItem{
			Source:      "reimbursement",
			Line:        line,
			PaymentID:   matched.raw.ID,
			ExternalID:  extID,
			Date:        matched.date,
			Amount:      matchedAmtStr,
			Currency:    matched.currency,
			Description: matchedDesc,
			Status:      matched.raw.Status + " -> paid",
			Reason:      reasonNote,
		})
		if matched.minorOK {
			getAcc(matched.currency).toMarkPaid += -matched.minor
		}
	}

	if batchCPErrReason != "" && !batchCPErrUsed {
		addAmbiguity(ReconcileAmbiguity{
			Source:       "batch",
			Reason:       batchCPErrReason,
			Details:      batchCPErrMessage,
			ActionNeeded: "укажите точное имя существующего контрагента в корневом поле counterparty",
		})
	}

	for _, e := range existing {
		if e.raw.Status != "unpaid" {
			continue
		}
		if e.date < opts.from || e.date > opts.to {
			continue
		}
		if batchCPID != "" && !e.cpIDs[batchCPID] {
			continue
		}
		if matchedByRequest[e.raw.ID] {
			continue
		}
		amtStr := e.raw.Amount
		if e.minorOK {
			amtStr = formatMinorUnits(e.minor)
		}
		report.Reimbursements.UntouchedOtherUnpaid.IDs = append(report.Reimbursements.UntouchedOtherUnpaid.IDs, e.raw.ID)
		report.Reimbursements.UntouchedOtherUnpaid.Items = append(report.Reimbursements.UntouchedOtherUnpaid.Items, ReconcilePaymentBrief{
			ID:          e.raw.ID,
			Date:        e.date,
			Amount:      amtStr,
			Currency:    e.currency,
			Status:      e.raw.Status,
			Description: strings.TrimSpace(deref(e.raw.Description)),
		})
	}
	report.Reimbursements.UntouchedOtherUnpaid.Count = len(report.Reimbursements.UntouchedOtherUnpaid.IDs)

	for i := range report.Ambiguities {
		report.Ambiguities[i].Number = i + 1
	}

	currencies := make([]string, 0, len(totalsMap))
	for c := range totalsMap {
		currencies = append(currencies, c)
	}
	sort.Strings(currencies)
	for _, c := range currencies {
		acc := totalsMap[c]
		report.TotalsByCurrency = append(report.TotalsByCurrency, ReconcileCurrencyTotal{
			Currency:          c,
			Purchases:         formatMinorUnits(acc.purchases),
			Refunds:           formatMinorUnits(acc.refunds),
			NetReimbursement:  formatMinorUnits(acc.purchases - acc.refunds),
			AlreadyReimbursed: formatMinorUnits(acc.alreadyReimbursed),
			ToMarkPaid:        formatMinorUnits(acc.toMarkPaid),
			FxDiff:            formatMinorUnits(acc.fxDiff),
		})
	}

	report.Summary = ReconcileSummary{
		OperationsInput:      len(input.Operations),
		ReimbursementsInput:  len(input.Reimbursements),
		Creates:              len(report.Changes.Creates),
		MarkPaid:             len(report.Changes.MarkPaid),
		RequestLines:         len(report.RequestLines),
		AlreadyReimbursed:    len(report.Reimbursements.AlreadyReimbursed),
		UntouchedOtherUnpaid: report.Reimbursements.UntouchedOtherUnpaid.Count,
		Duplicates:           len(report.Duplicates),
		Skipped:              len(report.Skipped),
		Ambiguities:          len(report.Ambiguities),
	}
	report.PlanHash = computeReconcilePlanHash(report)

	return report
}

func recordMatchedOperation(
	report *ReconcileReport,
	op parsedOp,
	m existingPayment,
	getAcc func(string) *currencyTotalsAcc,
	countedAlreadyReimbursedID map[string]bool,
	addOpTotals func(parsedOp),
) {
	amtStr := formatMinorUnits(op.minor)
	if m.raw.Status == "paid" {
		if op.kind == "fx_diff" {
			expl := fmt.Sprintf("курсовая разница уже существует в базе (%s, статус paid)", shortID(m.raw.ID))
			report.Skipped = append(report.Skipped, ReconcileSkipped{
				Source:      "operation",
				Line:        op.line,
				ExternalID:  op.extID,
				Date:        op.date,
				Amount:      amtStr,
				Currency:    op.currency,
				Description: op.description,
				Reason:      "duplicate",
				Explanation: expl,
			})
			report.Duplicates = append(report.Duplicates, ReconcileDuplicate{
				Source:            "existing",
				ItemSource:        "operation",
				Line:              op.line,
				ExternalID:        op.extID,
				Date:              op.date,
				Amount:            amtStr,
				Currency:          op.currency,
				Description:       op.description,
				ExistingPaymentID: m.raw.ID,
				Reason:            "duplicate",
			})
			report.RequestLines = append(report.RequestLines, ReconcileRequestLine{
				Line:              op.line,
				ExternalID:        op.extID,
				Kind:              op.kind,
				State:             "existing_paid",
				Date:              op.date,
				Amount:            amtStr,
				Currency:          op.currency,
				Description:       op.description,
				Tag:               op.tagName,
				Counterparty:      op.cpName,
				ExistingPaymentID: m.raw.ID,
			})
			addOpTotals(op)
			return
		}
		expl := fmt.Sprintf("совпал с уже оплаченным платежом %s", shortID(m.raw.ID))
		report.Skipped = append(report.Skipped, ReconcileSkipped{
			Source:      "operation",
			Line:        op.line,
			ExternalID:  op.extID,
			Date:        op.date,
			Amount:      amtStr,
			Currency:    op.currency,
			Description: op.description,
			Reason:      "already_reimbursed",
			Explanation: expl,
		})
		report.RequestLines = append(report.RequestLines, ReconcileRequestLine{
			Line:              op.line,
			ExternalID:        op.extID,
			Kind:              op.kind,
			State:             "already_reimbursed",
			Date:              op.date,
			Amount:            amtStr,
			Currency:          op.currency,
			Description:       op.description,
			Tag:               op.tagName,
			Counterparty:      op.cpName,
			ExistingPaymentID: m.raw.ID,
		})
		if !countedAlreadyReimbursedID[m.raw.ID] {
			countedAlreadyReimbursedID[m.raw.ID] = true
			report.Reimbursements.AlreadyReimbursed = append(report.Reimbursements.AlreadyReimbursed, ReconcileReimbursementItem{
				Source:      "operation",
				Line:        op.line,
				PaymentID:   m.raw.ID,
				ExternalID:  op.extID,
				Date:        op.date,
				Amount:      amtStr,
				Currency:    op.currency,
				Description: op.description,
				Status:      "paid",
				Reason:      expl,
			})
			getAcc(op.currency).alreadyReimbursed += -op.minor
		}
		return
	}

	expl := fmt.Sprintf("платёж уже существует в базе (%s, статус unpaid)", shortID(m.raw.ID))
	report.Skipped = append(report.Skipped, ReconcileSkipped{
		Source:      "operation",
		Line:        op.line,
		ExternalID:  op.extID,
		Date:        op.date,
		Amount:      amtStr,
		Currency:    op.currency,
		Description: op.description,
		Reason:      "duplicate",
		Explanation: expl,
	})
	report.Duplicates = append(report.Duplicates, ReconcileDuplicate{
		Source:            "existing",
		ItemSource:        "operation",
		Line:              op.line,
		ExternalID:        op.extID,
		Date:              op.date,
		Amount:            amtStr,
		Currency:          op.currency,
		Description:       op.description,
		ExistingPaymentID: m.raw.ID,
		Reason:            "duplicate",
	})
	report.RequestLines = append(report.RequestLines, ReconcileRequestLine{
		Line:              op.line,
		ExternalID:        op.extID,
		Kind:              op.kind,
		State:             "existing_unpaid",
		Date:              op.date,
		Amount:            amtStr,
		Currency:          op.currency,
		Description:       op.description,
		Tag:               op.tagName,
		Counterparty:      op.cpName,
		ExistingPaymentID: m.raw.ID,
	})
	addOpTotals(op)
}

type rbResolveInput struct {
	line          int
	paymentID     string
	extID         string
	date          string
	hasAmount     bool
	minor         int64
	currency      string
	defaultCur    func() string
	cpID          string
	tagID         string
	description   string
	amountDisplay string
}

func resolveReimbursementPayment(existing []existingPayment, in rbResolveInput) (existingPayment, *ReconcileAmbiguity) {
	if in.paymentID != "" {
		var exact []existingPayment
		var prefix []existingPayment
		for _, e := range existing {
			if e.raw.ID == in.paymentID {
				exact = append(exact, e)
			} else if strings.HasPrefix(e.raw.ID, in.paymentID) {
				prefix = append(prefix, e)
			}
		}
		matches := exact
		if len(matches) == 0 {
			matches = prefix
		}
		switch len(matches) {
		case 1:
			return matches[0], nil
		case 0:
			return existingPayment{}, &ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         in.line,
				ExternalID:   in.extID,
				Date:         in.date,
				Amount:       in.amountDisplay,
				Currency:     in.currency,
				Description:  in.description,
				Reason:       "payment_not_found",
				Details:      fmt.Sprintf("платёж %q для возмещения не найден в базе", in.paymentID),
				ActionNeeded: "проверьте paymentId в строке возмещения",
			}
		default:
			var ids []string
			for _, m := range matches {
				ids = append(ids, m.raw.ID)
			}
			return existingPayment{}, &ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         in.line,
				ExternalID:   in.extID,
				Date:         in.date,
				Amount:       in.amountDisplay,
				Currency:     in.currency,
				Description:  in.description,
				Reason:       "ambiguous_payment_id",
				Details:      fmt.Sprintf("префикс %q подходит к %d платежам", in.paymentID, len(matches)),
				CandidateIDs: ids,
				ActionNeeded: "укажите полный UUID платежа в paymentId",
			}
		}
	}

	if in.extID != "" {
		var matches []existingPayment
		for _, e := range existing {
			if containsExternalID(deref(e.raw.Description), in.extID) || containsExternalID(deref(e.raw.Details), in.extID) {
				matches = append(matches, e)
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			var ids []string
			for _, m := range matches {
				ids = append(ids, m.raw.ID)
			}
			return existingPayment{}, &ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         in.line,
				ExternalID:   in.extID,
				Date:         in.date,
				Amount:       in.amountDisplay,
				Currency:     in.currency,
				Description:  in.description,
				Reason:       "multiple_existing_matches",
				Details:      fmt.Sprintf("по externalId %s найдено %d платежей", in.extID, len(matches)),
				CandidateIDs: ids,
				ActionNeeded: "укажите явный paymentId для строки возмещения",
			}
		}
		if in.date == "" || !in.hasAmount {
			return existingPayment{}, &ReconcileAmbiguity{
				Source:       "reimbursement",
				Line:         in.line,
				ExternalID:   in.extID,
				Date:         in.date,
				Amount:       in.amountDisplay,
				Currency:     in.currency,
				Description:  in.description,
				Reason:       "payment_not_found",
				Details:      fmt.Sprintf("платёж по externalId %s не найден в базе", in.extID),
				ActionNeeded: "укажите paymentId или дату и сумму для поиска платежа",
			}
		}
	}

	if in.date == "" || !in.hasAmount {
		return existingPayment{}, &ReconcileAmbiguity{
			Source:       "reimbursement",
			Line:         in.line,
			ExternalID:   in.extID,
			Date:         in.date,
			Amount:       in.amountDisplay,
			Currency:     in.currency,
			Description:  in.description,
			Reason:       "insufficient_match_fields",
			Details:      "для поиска платежа возмещения нужен paymentId или пара date + amount",
			ActionNeeded: "укажите paymentId либо date и amount",
		}
	}

	cur := in.currency
	if cur == "" {
		cur = in.defaultCur()
	}

	var matches []existingPayment
	for _, e := range existing {
		if !e.minorOK || e.date != in.date || e.minor != in.minor || e.currency != cur {
			continue
		}
		if in.cpID != "" && !e.cpIDs[in.cpID] {
			continue
		}
		if in.tagID != "" && !e.tagIDs[in.tagID] {
			continue
		}
		matches = append(matches, e)
	}

	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return existingPayment{}, &ReconcileAmbiguity{
			Source:       "reimbursement",
			Line:         in.line,
			ExternalID:   in.extID,
			Date:         in.date,
			Amount:       formatMinorUnits(in.minor),
			Currency:     cur,
			Description:  in.description,
			Reason:       "payment_not_found",
			Details:      fmt.Sprintf("платёж за %s на %s %s не найден в базе", in.date, formatMinorUnits(in.minor), cur),
			ActionNeeded: "проверьте реквизиты или укажите paymentId",
		}
	default:
		var ids []string
		for _, m := range matches {
			ids = append(ids, m.raw.ID)
		}
		return existingPayment{}, &ReconcileAmbiguity{
			Source:       "reimbursement",
			Line:         in.line,
			ExternalID:   in.extID,
			Date:         in.date,
			Amount:       formatMinorUnits(in.minor),
			Currency:     cur,
			Description:  in.description,
			Reason:       "multiple_existing_matches",
			Details:      fmt.Sprintf("по дате %s и сумме %s %s найдено %d платежей", in.date, formatMinorUnits(in.minor), cur, len(matches)),
			CandidateIDs: ids,
			ActionNeeded: "укажите явный paymentId или уточните tag/counterparty",
		}
	}
}

const partialApplyRerunAdvice = "повторяйте --apply только после нового read-only превью (reconcile без --apply), чтобы сверить строки из unknown и избежать повторного начисления"

func computeReconcilePlanHash(r ReconcileReport) string {
	type planSnapshot struct {
		RequestID        string                        `json:"requestId"`
		Counterparty     string                        `json:"counterparty"`
		Period           ReconcilePeriodReport         `json:"period"`
		Changes          ReconcileChangesReport        `json:"changes"`
		RequestLines     []ReconcileRequestLine        `json:"requestLines"`
		Reimbursements   ReconcileReimbursementsReport `json:"reimbursements"`
		Duplicates       []ReconcileDuplicate          `json:"duplicates"`
		Skipped          []ReconcileSkipped            `json:"skipped"`
		Ambiguities      []ReconcileAmbiguity          `json:"ambiguities"`
		TotalsByCurrency []ReconcileCurrencyTotal      `json:"totalsByCurrency"`
		Summary          ReconcileSummary              `json:"summary"`
	}
	raw, _ := json.Marshal(planSnapshot{
		RequestID:        r.RequestID,
		Counterparty:     r.Counterparty,
		Period:           r.Period,
		Changes:          r.Changes,
		RequestLines:     r.RequestLines,
		Reimbursements:   r.Reimbursements,
		Duplicates:       r.Duplicates,
		Skipped:          r.Skipped,
		Ambiguities:      r.Ambiguities,
		TotalsByCurrency: r.TotalsByCurrency,
		Summary:          r.Summary,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func validatePlanForApply(r *ReconcileReport) error {
	if len(r.Ambiguities) > 0 {
		return ambiguous("%s", formatAmbiguitiesError(r.Ambiguities))
	}
	for _, c := range r.Changes.Creates {
		if c.Status != "unpaid" {
			return usageErr("недопустимый статус создания %q для строки #%d", c.Status, c.Line)
		}
		if c.Date < r.Period.From || c.Date > r.Period.To {
			return usageErr("строка #%d (%s) выходит за период %s — %s", c.Line, c.Date, r.Period.From, r.Period.To)
		}
	}
	for _, m := range r.Changes.MarkPaid {
		if m.FromStatus != "unpaid" || m.ToStatus != "paid" {
			return usageErr("недопустимый переход статуса %s -> %s для платежа %s", m.FromStatus, m.ToStatus, m.PaymentID)
		}
		if m.Date < r.Period.From || m.Date > r.Period.To {
			return usageErr("платёж %s (%s) выходит за период %s — %s", m.PaymentID, m.Date, r.Period.From, r.Period.To)
		}
	}
	return nil
}

func applyReconcilePlan(ctx context.Context, client *api.Client, report *ReconcileReport) error {
	if err := validatePlanForApply(report); err != nil {
		return err
	}

	res := &ReconcileApplyResult{
		ConfirmedCreates:   []ReconcileCreateChange{},
		UnknownCreates:     []ReconcileCreateChange{},
		NotStartedCreates:  []ReconcileCreateChange{},
		ConfirmedMarkPaid:  []ReconcileMarkPaidChange{},
		UnknownMarkPaid:    []ReconcileMarkPaidChange{},
		NotStartedMarkPaid: []ReconcileMarkPaidChange{},
	}
	report.Mode = "apply"

	for i := range report.Changes.Creates {
		c := &report.Changes.Creates[i]
		req := api.CreatePayment{
			Status:   "unpaid",
			Amount:   c.Amount,
			Currency: c.Currency,
			Date:     c.Date,
		}
		if c.Description != "" {
			desc := c.Description
			req.Description = &desc
		}
		if c.TagID != "" {
			req.TagIDs = []string{c.TagID}
		}
		if c.CounterpartyID != "" {
			req.CounterpartyIDs = []string{c.CounterpartyID}
		}
		created, err := client.CreatePayment(ctx, req)
		if err != nil {
			res.Partial = true
			res.UnknownCreates = append(res.UnknownCreates, *c)
			if i+1 < len(report.Changes.Creates) {
				res.NotStartedCreates = append(res.NotStartedCreates, report.Changes.Creates[i+1:]...)
			}
			res.NotStartedMarkPaid = append(res.NotStartedMarkPaid, report.Changes.MarkPaid...)
			res.RerunAdvice = partialApplyRerunAdvice
			report.ApplyResult = res
			return fmt.Errorf("частичное применение (создание строки #%d): %w; %s", c.Line, err, partialApplyRerunAdvice)
		}
		c.CreatedID = created.ID
		if c.requestLineIdx >= 0 && c.requestLineIdx < len(report.RequestLines) {
			report.RequestLines[c.requestLineIdx].CreatedPaymentID = created.ID
			report.RequestLines[c.requestLineIdx].State = "created"
		}
		res.ConfirmedCreates = append(res.ConfirmedCreates, *c)
	}

	if len(report.Changes.MarkPaid) > 0 {
		ids := make([]string, 0, len(report.Changes.MarkPaid))
		byID := make(map[string]int, len(report.Changes.MarkPaid))
		for i, m := range report.Changes.MarkPaid {
			ids = append(ids, m.PaymentID)
			byID[m.PaymentID] = i
		}
		resp, err := client.BulkUpdatePaymentStatus(ctx, ids, "paid")
		if err != nil {
			res.Partial = true
			res.RerunAdvice = partialApplyRerunAdvice
			var partialErr *api.BulkStatusPartialError
			if errors.As(err, &partialErr) {
				for _, id := range partialErr.ConfirmedIDs {
					if idx, ok := byID[id]; ok {
						report.Changes.MarkPaid[idx].Applied = true
						res.ConfirmedMarkPaid = append(res.ConfirmedMarkPaid, report.Changes.MarkPaid[idx])
					}
				}
				for _, id := range partialErr.UnknownIDs {
					if idx, ok := byID[id]; ok {
						res.UnknownMarkPaid = append(res.UnknownMarkPaid, report.Changes.MarkPaid[idx])
					}
				}
				for _, id := range partialErr.NotStartedIDs {
					if idx, ok := byID[id]; ok {
						res.NotStartedMarkPaid = append(res.NotStartedMarkPaid, report.Changes.MarkPaid[idx])
					}
				}
			} else {
				res.UnknownMarkPaid = append(res.UnknownMarkPaid, report.Changes.MarkPaid...)
			}
			report.ApplyResult = res
			return fmt.Errorf("частичное применение (отметка paid): %w; %s", err, partialApplyRerunAdvice)
		}
		updated := make(map[string]bool, len(resp.UpdatedIDs))
		for _, id := range resp.UpdatedIDs {
			updated[id] = true
		}
		for i := range report.Changes.MarkPaid {
			if updated[report.Changes.MarkPaid[i].PaymentID] {
				report.Changes.MarkPaid[i].Applied = true
				res.ConfirmedMarkPaid = append(res.ConfirmedMarkPaid, report.Changes.MarkPaid[i])
			} else {
				res.UnknownMarkPaid = append(res.UnknownMarkPaid, report.Changes.MarkPaid[i])
			}
		}
		if len(res.UnknownMarkPaid) > 0 {
			res.Partial = true
			res.RerunAdvice = partialApplyRerunAdvice
			report.ApplyResult = res
			return classed(exit.NotApplied, "api",
				"частичное применение (отметка paid): сервер не подтвердил %d из %d платежей; %s",
				len(res.UnknownMarkPaid), len(report.Changes.MarkPaid), partialApplyRerunAdvice)
		}
	}

	report.Applied = true
	report.ApplyResult = res
	return nil
}

func printPartialApplyStderr(res *ReconcileApplyResult) {
	fmt.Fprintln(os.Stderr, "Частичное применение сверки:")
	fmt.Fprintf(os.Stderr, "  подтверждено:  создано %d, отмечено paid %d\n", len(res.ConfirmedCreates), len(res.ConfirmedMarkPaid))
	for _, c := range res.ConfirmedCreates {
		fmt.Fprintf(os.Stderr, "    + строка #%d -> %s (%s %s)\n", c.Line, c.CreatedID, c.Amount, c.Currency)
	}
	for _, m := range res.ConfirmedMarkPaid {
		fmt.Fprintf(os.Stderr, "    ✓ %s (%s %s -> paid)\n", m.PaymentID, m.Amount, m.Currency)
	}
	fmt.Fprintf(os.Stderr, "  неизвестно:    создание %d, отметка paid %d\n", len(res.UnknownCreates), len(res.UnknownMarkPaid))
	for _, c := range res.UnknownCreates {
		fmt.Fprintf(os.Stderr, "    ? строка #%d (%s %s)\n", c.Line, c.Amount, c.Currency)
	}
	for _, m := range res.UnknownMarkPaid {
		fmt.Fprintf(os.Stderr, "    ? %s (%s %s)\n", m.PaymentID, m.Amount, m.Currency)
	}
	fmt.Fprintf(os.Stderr, "  не начато:     создание %d, отметка paid %d\n", len(res.NotStartedCreates), len(res.NotStartedMarkPaid))
	if res.RerunAdvice != "" {
		fmt.Fprintf(os.Stderr, "  действие:      %s\n", res.RerunAdvice)
	}
}

func indexExistingPayments(payments []api.Payment) []existingPayment {
	out := make([]existingPayment, 0, len(payments))
	for _, p := range payments {
		minor, err := parseMinorUnits(p.Amount, true)
		tags := make(map[string]bool, len(p.Tags))
		for _, t := range p.Tags {
			tags[t.ID] = true
		}
		cps := make(map[string]bool, len(p.Counterparties))
		for _, c := range p.Counterparties {
			cps[c.ID] = true
		}
		out = append(out, existingPayment{
			raw:      p,
			date:     output.Date(p.Date),
			minor:    minor,
			minorOK:  err == nil,
			currency: strings.ToUpper(strings.TrimSpace(p.Currency)),
			tagIDs:   tags,
			cpIDs:    cps,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].date != out[j].date {
			return out[i].date < out[j].date
		}
		return out[i].raw.ID < out[j].raw.ID
	})
	return out
}

func findNearDuplicates(existing []existingPayment, used map[string]bool, op parsedOp) []existingPayment {
	var found []existingPayment
	for _, e := range existing {
		if used[e.raw.ID] || !e.minorOK {
			continue
		}
		if e.minor != op.minor || e.currency != op.currency {
			continue
		}
		if e.date != op.date && (op.postedDate == "" || e.date != op.postedDate) {
			continue
		}
		if !matchPaymentCounterparty(e, op.cpID) {
			continue
		}
		found = append(found, e)
	}
	return found
}

func matchPaymentCounterparty(e existingPayment, cpID string) bool {
	if cpID == "" {
		return len(e.cpIDs) == 0
	}
	return e.cpIDs[cpID]
}

func matchPaymentTag(e existingPayment, tagID string) bool {
	if tagID == "" {
		return len(e.tagIDs) == 0
	}
	return e.tagIDs[tagID]
}

// buildOperationDescription включает externalId в описание, если его там ещё нет:
// API CreatePayment не принимает отдельное поле details, поэтому токен в описании
// обеспечивает повторное сопоставление по externalId при перезапуске.
func buildOperationDescription(op ReconcileOperation, kind, extID string) string {
	desc := strings.TrimSpace(op.Description)
	if desc == "" && kind == "fx_diff" {
		desc = defaultFxDiffDescription
	}
	if desc == "" {
		desc = strings.TrimSpace(op.Merchant)
	}
	if extID != "" && !containsExternalID(desc, extID) {
		if desc == "" {
			return "[" + extID + "]"
		}
		return desc + " [" + extID + "]"
	}
	return desc
}

func containsExternalID(text, extID string) bool {
	needle := strings.ToLower(strings.TrimSpace(extID))
	if needle == "" || text == "" {
		return false
	}
	hay := strings.ToLower(text)
	offset := 0
	for {
		idx := strings.Index(hay[offset:], needle)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(needle)
		leftOK := start == 0
		if !leftOK {
			r, _ := utf8.DecodeLastRuneInString(hay[:start])
			leftOK = !isExternalIDTokenRune(r)
		}
		rightOK := end == len(hay)
		if !rightOK {
			r, _ := utf8.DecodeRuneInString(hay[end:])
			rightOK = !isExternalIDTokenRune(r)
		}
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
}

func isExternalIDTokenRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

// parseMinorUnits разбирает точную десятичную сумму в минорные единицы (int64)
// без float64. При allowTrailingZeros (для ответов БД) допускаются лишние нули
// после второго знака дробной части.
func parseMinorUnits(raw string, allowTrailingZeros bool) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("пустая сумма")
	}
	neg := false
	switch s[0] {
	case '-':
		neg = true
		s = s[1:]
	case '+':
		s = s[1:]
	}
	if s == "" {
		return 0, fmt.Errorf("некорректная сумма %q", raw)
	}
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	if hasDot && strings.Contains(fracPart, ".") {
		return 0, fmt.Errorf("некорректная сумма %q", raw)
	}
	if intPart == "" && fracPart == "" {
		return 0, fmt.Errorf("некорректная сумма %q", raw)
	}
	if allowTrailingZeros && len(fracPart) > 2 {
		fracPart = strings.TrimRight(fracPart, "0")
	}
	if len(fracPart) > 2 {
		return 0, fmt.Errorf("сумма %q содержит больше 2 знаков после точки", raw)
	}
	for i := 0; i < len(intPart); i++ {
		if intPart[i] < '0' || intPart[i] > '9' {
			return 0, fmt.Errorf("некорректная сумма %q", raw)
		}
	}
	for i := 0; i < len(fracPart); i++ {
		if fracPart[i] < '0' || fracPart[i] > '9' {
			return 0, fmt.Errorf("некорректная сумма %q", raw)
		}
	}
	var whole uint64
	if intPart != "" {
		v, err := strconv.ParseUint(intPart, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("сумма %q вне диапазона", raw)
		}
		whole = v
	}
	var frac uint64
	switch len(fracPart) {
	case 1:
		frac = uint64(fracPart[0]-'0') * 10
	case 2:
		frac = uint64(fracPart[0]-'0')*10 + uint64(fracPart[1]-'0')
	}
	if whole > (math.MaxInt64-frac)/100 {
		return 0, fmt.Errorf("сумма %q вне диапазона", raw)
	}
	total := int64(whole*100 + frac)
	if neg {
		return -total, nil
	}
	return total, nil
}

func formatMinorUnits(minor int64) string {
	sign := ""
	var abs uint64
	if minor < 0 {
		sign = "-"
		abs = uint64(-(minor + 1)) + 1
	} else {
		abs = uint64(minor)
	}
	return fmt.Sprintf("%s%d.%02d", sign, abs/100, abs%100)
}

func formatExactHumanAmount(decimalStr, currency string) string {
	s := strings.TrimSpace(decimalStr)
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	intPart, frac, hasDot := strings.Cut(s, ".")
	if !hasDot {
		frac = "00"
	} else if len(frac) == 1 {
		frac += "0"
	}
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteRune('\u00a0')
		}
		b.WriteRune(r)
	}
	if currency == "" {
		return sign + b.String() + "," + frac
	}
	return sign + b.String() + "," + frac + " " + output.Currency(currency)
}

func isSupportedCurrency(c string) bool {
	return c == "RUB" || c == "USD" || c == "KZT"
}

func tagErrReason(err error) string {
	if _, kind := classify(err); kind == "ambiguous" {
		return "ambiguous_tag"
	}
	return "unknown_tag"
}

func counterpartyErrReason(err error) string {
	if _, kind := classify(err); kind == "ambiguous" {
		return "ambiguous_counterparty"
	}
	return "unknown_counterparty"
}

func signMismatchDetails(kind string, minor int64) string {
	amt := formatMinorUnits(minor)
	switch kind {
	case "purchase":
		return fmt.Sprintf("покупка (purchase) должна быть отрицательной, получено %s", amt)
	case "reimbursed":
		return fmt.Sprintf("возмещённая операция (reimbursed) должна быть отрицательной, получено %s", amt)
	case "refund":
		return fmt.Sprintf("возврат (refund) должен быть положительным, получено %s", amt)
	default:
		return fmt.Sprintf("курсовая разница (fx_diff) не может быть нулевой, получено %s", amt)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func formatAmbiguitiesError(items []ReconcileAmbiguity) string {
	var b strings.Builder
	fmt.Fprintf(&b, "нельзя применить сверку: найдено %d %s, запись не выполнена:",
		len(items), plural(len(items), "неоднозначность", "неоднозначности", "неоднозначностей"))
	for _, a := range items {
		loc := a.Source
		if a.Line > 0 {
			loc = fmt.Sprintf("%s #%d", a.Source, a.Line)
		}
		fmt.Fprintf(&b, "\n%d. [%s] %s: %s — %s", a.Number, loc, a.Reason, a.Details, a.ActionNeeded)
	}
	return b.String()
}

func printReconcileReport(r ReconcileReport) {
	modeLabel := output.Yellow("dry-run (только чтение)")
	if r.Applied {
		modeLabel = output.Green("apply (изменения применены)")
	}
	header := "Сверка"
	if r.RequestID != "" {
		header += " · заявка " + r.RequestID
	}
	if r.Counterparty != "" {
		header += " · " + r.Counterparty
	}
	fmt.Printf("%s · %s\n", output.Bold(header), modeLabel)
	if r.PlanHash != "" {
		fmt.Printf("%s %s\n", output.Dim("plan-hash:"), r.PlanHash)
	}
	fmt.Println()

	fmt.Println(output.Bold("1. Период"))
	fmt.Printf("  запрошен: %s — %s\n", r.Period.From, r.Period.To)
	if r.Period.ExistingEarliest == "" {
		fmt.Println("  в базе:   платежей нет · пересечение: нет")
	} else {
		overlap := output.Green("нет")
		if r.Period.OverlapWithExisting {
			overlap = output.Yellow("да")
		}
		fmt.Printf("  в базе:   %s — %s (в периоде: %d) · пересечение: %s\n",
			r.Period.ExistingEarliest, r.Period.ExistingLatest, r.Period.ExistingCountInPeriod, overlap)
	}

	fmt.Println()
	if r.Applied {
		fmt.Println(output.Bold("2. Применённые изменения"))
	} else {
		fmt.Println(output.Bold("2. Что изменится"))
	}
	fmt.Printf("  Создание платежей (status: unpaid): %d\n", len(r.Changes.Creates))
	if len(r.Changes.Creates) > 0 {
		t := output.NewTable("СТР", "ДАТА", "СУММА", "ТИП", "ТЕГ", "ОПИСАНИЕ", "СТАТУС").RightAlign(2)
		for _, c := range r.Changes.Creates {
			st := c.Status
			if c.CreatedID != "" {
				st = "created:" + shortID(c.CreatedID)
			}
			t.Add(fmt.Sprintf("#%d", c.Line), c.Date, formatExactHumanAmount(c.Amount, c.Currency),
				c.Kind, c.Tag, c.Description, st)
		}
		t.Render(os.Stdout)
	}
	fmt.Printf("  Отметка оплаченными (unpaid -> paid): %d\n", len(r.Changes.MarkPaid))
	if len(r.Changes.MarkPaid) > 0 {
		t := output.NewTable("СТР", "ID", "ДАТА", "СУММА", "ОПИСАНИЕ", "ПЕРЕХОД").RightAlign(3)
		for _, m := range r.Changes.MarkPaid {
			tr := m.FromStatus + " -> " + m.ToStatus
			if m.Applied {
				tr += " (ok)"
			}
			t.Add(fmt.Sprintf("#%d", m.Line), shortID(m.PaymentID), m.Date,
				formatExactHumanAmount(m.Amount, m.Currency), m.Description, tr)
		}
		t.Render(os.Stdout)
	}

	fmt.Println()
	fmt.Printf("%s (%d)\n", output.Bold("3. Строки заявки"), len(r.RequestLines))
	if len(r.RequestLines) == 0 {
		fmt.Println("  нет")
	} else {
		t := output.NewTable("СТР", "СОСТОЯНИЕ", "ТИП", "ДАТА", "СУММА", "ТЕГ", "ОПИСАНИЕ", "ID").RightAlign(4)
		for _, rl := range r.RequestLines {
			id := firstNonEmpty(shortID(rl.CreatedPaymentID), shortID(rl.ExistingPaymentID))
			t.Add(fmt.Sprintf("#%d", rl.Line), rl.State, rl.Kind, rl.Date,
				formatExactHumanAmount(rl.Amount, rl.Currency), rl.Tag, rl.Description, output.Dim(id))
		}
		t.Render(os.Stdout)
	}

	fmt.Println()
	fmt.Println(output.Bold("4. Возмещения"))
	fmt.Printf("  Уже возмещено: %d\n", len(r.Reimbursements.AlreadyReimbursed))
	if len(r.Reimbursements.AlreadyReimbursed) > 0 {
		t := output.NewTable("ИСТОЧНИК", "СТР", "ДАТА", "СУММА", "ОПИСАНИЕ", "ID", "СТАТУС").RightAlign(3)
		for _, item := range r.Reimbursements.AlreadyReimbursed {
			t.Add(item.Source, fmt.Sprintf("#%d", item.Line), item.Date,
				formatExactHumanAmount(item.Amount, item.Currency), item.Description, output.Dim(shortID(item.PaymentID)), item.Status)
		}
		t.Render(os.Stdout)
	}
	fmt.Printf("  К отметке оплаченными: %d\n", len(r.Reimbursements.ToMarkPaid))
	if len(r.Reimbursements.ToMarkPaid) > 0 {
		t := output.NewTable("СТР", "ДАТА", "СУММА", "ОПИСАНИЕ", "ID", "СТАТУС").RightAlign(2)
		for _, item := range r.Reimbursements.ToMarkPaid {
			t.Add(fmt.Sprintf("#%d", item.Line), item.Date,
				formatExactHumanAmount(item.Amount, item.Currency), item.Description, output.Dim(shortID(item.PaymentID)), item.Status)
		}
		t.Render(os.Stdout)
	}
	fmt.Printf("  Не затронутые неоплаченные в периоде: %d\n", r.Reimbursements.UntouchedOtherUnpaid.Count)
	if r.Reimbursements.UntouchedOtherUnpaid.Count > 0 {
		t := output.NewTable("ID", "ДАТА", "СУММА", "ОПИСАНИЕ").RightAlign(2)
		for _, u := range r.Reimbursements.UntouchedOtherUnpaid.Items {
			t.Add(shortID(u.ID), u.Date, formatExactHumanAmount(u.Amount, u.Currency), u.Description)
		}
		t.Render(os.Stdout)
	}

	fmt.Println()
	fmt.Printf("%s (%d)\n", output.Bold("5. Дубликаты"), len(r.Duplicates))
	if len(r.Duplicates) == 0 {
		fmt.Println("  нет")
	} else {
		t := output.NewTable("ИСТОЧНИК", "СТР", "ДАТА", "СУММА", "ОПИСАНИЕ", "СОВПАДЕНИЕ", "ПРИЧИНА").RightAlign(3)
		for _, d := range r.Duplicates {
			ref := shortID(d.ExistingPaymentID)
			if ref == "" && d.DuplicateOfLine > 0 {
				ref = fmt.Sprintf("строка #%d", d.DuplicateOfLine)
			}
			t.Add(d.Source, fmt.Sprintf("#%d", d.Line), d.Date,
				formatExactHumanAmount(d.Amount, d.Currency), d.Description, ref, d.Reason)
		}
		t.Render(os.Stdout)
	}

	fmt.Println()
	fmt.Printf("%s (%d)\n", output.Bold("6. Пропущено"), len(r.Skipped))
	if len(r.Skipped) == 0 {
		fmt.Println("  нет")
	} else {
		t := output.NewTable("ИСТОЧНИК", "СТР", "ДАТА", "СУММА", "ПРИЧИНА", "ПОЯСНЕНИЕ").RightAlign(3)
		for _, sk := range r.Skipped {
			amt := sk.Amount
			if amt != "" && sk.Currency != "" {
				amt = formatExactHumanAmount(amt, sk.Currency)
			}
			t.Add(sk.Source, fmt.Sprintf("#%d", sk.Line), sk.Date, amt, sk.Reason, sk.Explanation)
		}
		t.Render(os.Stdout)
	}

	fmt.Println()
	fmt.Printf("%s (%d)\n", output.Bold("7. Неоднозначности"), len(r.Ambiguities))
	if len(r.Ambiguities) == 0 {
		fmt.Println("  нет")
	} else {
		for _, a := range r.Ambiguities {
			loc := a.Source
			if a.Line > 0 {
				loc = fmt.Sprintf("%s #%d", a.Source, a.Line)
			}
			fmt.Printf("  %d. [%s] %s: %s\n", a.Number, loc, output.Yellow(a.Reason), a.Details)
			if len(a.CandidateIDs) > 0 {
				shortIDs := make([]string, len(a.CandidateIDs))
				for i, id := range a.CandidateIDs {
					shortIDs[i] = shortID(id)
				}
				fmt.Printf("     кандидаты: %s\n", strings.Join(shortIDs, ", "))
			}
			fmt.Printf("     действие:  %s\n", a.ActionNeeded)
		}
	}

	fmt.Println()
	fmt.Println(output.Bold("8. Итоги"))
	if len(r.TotalsByCurrency) == 0 {
		fmt.Println("  сумм нет")
	} else {
		t := output.NewTable("ВАЛЮТА", "ПОКУПКИ", "ВОЗВРАТЫ", "К ВОЗМЕЩЕНИЮ", "УЖЕ ВОЗМЕЩЕНО", "К ОТМЕТКЕ PAID", "КУРС. РАЗНИЦА").
			RightAlign(1, 2, 3, 4, 5, 6)
		for _, tot := range r.TotalsByCurrency {
			t.Add(
				tot.Currency,
				formatExactHumanAmount(tot.Purchases, tot.Currency),
				formatExactHumanAmount(tot.Refunds, tot.Currency),
				formatExactHumanAmount(tot.NetReimbursement, tot.Currency),
				formatExactHumanAmount(tot.AlreadyReimbursed, tot.Currency),
				formatExactHumanAmount(tot.ToMarkPaid, tot.Currency),
				formatExactHumanAmount(tot.FxDiff, tot.Currency),
			)
		}
		t.Render(os.Stdout)
	}
	fmt.Printf("\nвход: %d опер., %d возмещ. · создать: %d · оплатить: %d · дубликаты: %d · пропущено: %d · неоднозначности: %d · не затронуто unpaid: %d\n",
		r.Summary.OperationsInput, r.Summary.ReimbursementsInput,
		r.Summary.Creates, r.Summary.MarkPaid,
		r.Summary.Duplicates, r.Summary.Skipped,
		r.Summary.Ambiguities, r.Summary.UntouchedOtherUnpaid)
}
