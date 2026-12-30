package command

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Kaidstor/finances-kai/internal/api"
	"github.com/Kaidstor/finances-kai/internal/exit"
)

type reconcileFakeServer struct {
	mu          sync.Mutex
	payments    []api.Payment
	tags        []api.Tag
	cps         []api.Counterparty
	writeCount  int
	createCalls []api.CreatePayment
	bulkCalls   []api.BulkStatusRequest
	failPostAt  int
	nextID      int
	srv         *httptest.Server
}

func newReconcileFakeServer(t *testing.T, payments []api.Payment, tags []api.Tag, cps []api.Counterparty) *reconcileFakeServer {
	t.Helper()
	f := &reconcileFakeServer{
		payments: append([]api.Payment(nil), payments...),
		tags:     append([]api.Tag(nil), tags...),
		cps:      append([]api.Counterparty(nil), cps...),
	}
	tagByID := map[string]api.Tag{}
	for _, tg := range tags {
		tagByID[tg.ID] = tg
	}
	cpByID := map[string]api.Counterparty{}
	for _, c := range cps {
		cpByID[c.ID] = c
	}

	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")

		switch r.Method + " " + r.URL.Path {
		case "GET /api/payments":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": f.payments})
		case "GET /api/tags":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": f.tags})
		case "GET /api/counterparties":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": f.cps})
		case "POST /api/payments":
			f.writeCount++
			var req api.CreatePayment
			json.NewDecoder(r.Body).Decode(&req)
			f.createCalls = append(f.createCalls, req)
			if f.failPostAt > 0 && len(f.createCalls) == f.failPostAt {
				w.WriteHeader(http.StatusInternalServerError)
				json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "simulated create failure"})
				return
			}
			f.nextID++
			created := api.Payment{
				ID:                   fmt.Sprintf("aaaaaaaa-0000-0000-0000-%012d", f.nextID),
				Status:               req.Status,
				Amount:               req.Amount,
				Currency:             req.Currency,
				AmountInBaseCurrency: req.Amount,
				BaseCurrency:         req.Currency,
				Date:                 req.Date + " 00:00:00",
				Description:          req.Description,
			}
			for _, id := range req.TagIDs {
				if tg, ok := tagByID[id]; ok {
					created.Tags = append(created.Tags, tg)
				}
			}
			for _, id := range req.CounterpartyIDs {
				if c, ok := cpByID[id]; ok {
					created.Counterparties = append(created.Counterparties, c)
				}
			}
			f.payments = append(f.payments, created)
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": created})
		case "PATCH /api/payments/bulk-status":
			f.writeCount++
			var req api.BulkStatusRequest
			json.NewDecoder(r.Body).Decode(&req)
			f.bulkCalls = append(f.bulkCalls, req)
			want := map[string]bool{}
			for _, id := range req.IDs {
				want[id] = true
			}
			updated := []string{}
			for i := range f.payments {
				if want[f.payments[i].ID] {
					f.payments[i].Status = req.Status
					updated = append(updated, f.payments[i].ID)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    api.BulkStatusResponse{UpdatedIDs: updated, Status: req.Status},
			})
		default:
			if r.Method != http.MethodGet {
				f.writeCount++
			}
			t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)

	t.Setenv("FINANCES_KAI_HOME", t.TempDir())
	t.Setenv("FINANCES_KAI_URL", f.srv.URL)
	t.Setenv("FINANCES_KAI_TOKEN", "test-token")
	t.Setenv("FINANCES_KAI_PROFILE", "")
	t.Setenv("FINANCES_KAI_TOKEN_REF", "")
	return f
}

func (f *reconcileFakeServer) resetCounts() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeCount = 0
	f.createCalls = nil
	f.bulkCalls = nil
}

func (f *reconcileFakeServer) statusOf(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.payments {
		if p.ID == id {
			return p.Status
		}
	}
	return ""
}

func writeReconcileFixture(t *testing.T, in ReconcileInput) string {
	t.Helper()
	raw, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	path := filepath.Join(t.TempDir(), "reconcile.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return path
}

func decodeReconcileReport(t *testing.T, stdout string) ReconcileReport {
	t.Helper()
	e := decode(t, stdout)
	var rep ReconcileReport
	if err := json.Unmarshal(e.Data, &rep); err != nil {
		t.Fatalf("unmarshal ReconcileReport: %v\n%s", err, e.Data)
	}
	return rep
}

func testCatalog() ([]api.Tag, []api.Counterparty) {
	tags := []api.Tag{
		{ID: "t-cloud", Name: "CloudHost"},
		{ID: "t-dns", Name: "DNSPro"},
		{ID: "t-ai", Name: "AI Tool"},
		{ID: "t-fx", Name: "Комиссия"},
	}
	cps := []api.Counterparty{
		{ID: "cp-acme", Name: "Acme Corp", Type: "organization"},
		{ID: "cp-other", Name: "Beta LLC", Type: "organization"},
	}
	return tags, cps
}

func TestReconcileDryRunPreviewAndAllSections(t *testing.T) {
	tags, cps := testCatalog()
	acme := cps[0]
	existing := []api.Payment{
		{
			ID: "11111111-0000-0000-0000-000000000001", Status: "unpaid",
			Amount: "-50.00", Currency: "USD", Date: "2026-09-02 00:00:00",
			Description: strPtr("CloudHost hosting [EXT-EXISTING]"),
			Tags:        []api.Tag{tags[0]}, Counterparties: []api.Counterparty{acme},
		},
		{
			ID: "11111111-0000-0000-0000-000000000002", Status: "unpaid",
			Amount: "-20.00", Currency: "USD", Date: "2026-09-03 00:00:00",
			Description: strPtr("DNSPro renewal"),
			Tags:        []api.Tag{tags[1]}, Counterparties: []api.Counterparty{acme},
		},
		{
			ID: "11111111-0000-0000-0000-000000000003", Status: "unpaid",
			Amount: "-99.00", Currency: "USD", Date: "2026-09-04 00:00:00",
			Description: strPtr("Other request payment"),
			Tags:        []api.Tag{tags[2]}, Counterparties: []api.Counterparty{acme},
		},
		{
			ID: "11111111-0000-0000-0000-000000000004", Status: "paid",
			Amount: "-15.00", Currency: "USD", Date: "2026-09-01 00:00:00",
			Description: strPtr("AI Tool seats [EXT-PAID]"),
			Tags:        []api.Tag{tags[2]}, Counterparties: []api.Counterparty{acme},
		},
	}
	srv := newReconcileFakeServer(t, existing, tags, cps)

	fixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-09",
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{ExternalID: "EXT-NEW-1", RequestID: "REQ-2026-09", Date: "2026-09-05", Amount: "-120.00", Merchant: "CloudHost", Tag: "CloudHost"},
			{ExternalID: "EXT-EXISTING", RequestID: "REQ-2026-09", Date: "2026-09-02", Amount: "-50.00", Description: "CloudHost hosting", Tag: "CloudHost"},
			{ExternalID: "EXT-PAID", RequestID: "REQ-2026-09", Date: "2026-09-01", Amount: "-15.00", Description: "AI Tool seats", Tag: "AI Tool"},
			{RequestID: "REQ-2026-09", Date: "2026-09-06", PostedDate: "HOLD", Amount: "-10.00", Merchant: "DNSPro", Tag: "DNSPro"},
			{RequestID: "REQ-2026-09", Date: "2026-09-07", Amount: "-30.00", Merchant: "Mystery", Kind: "unknown"},
		},
		Reimbursements: []ReconcileReimbursement{
			{RequestID: "REQ-2026-09", PaymentID: "11111111-0000-0000-0000-000000000002", Amount: "-20.00", Currency: "USD"},
		},
	})

	code, stdout, stderr := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK {
		t.Fatalf("dry-run json: exit=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	if srv.writeCount != 0 {
		t.Fatalf("dry-run сделал %d записей, ожидалось 0", srv.writeCount)
	}

	rep := decodeReconcileReport(t, stdout)
	if rep.Mode != "dry-run" || rep.Applied || rep.PlanHash == "" {
		t.Fatalf("неожиданный заголовок отчёта: mode=%q applied=%v hash=%q", rep.Mode, rep.Applied, rep.PlanHash)
	}
	if !rep.Period.OverlapWithExisting || rep.Period.ExistingLatest != "2026-09-04" || rep.Period.ExistingCountInPeriod != 4 {
		t.Errorf("period: %+v", rep.Period)
	}
	if len(rep.Changes.Creates) != 1 || rep.Changes.Creates[0].Status != "unpaid" {
		t.Errorf("creates: %+v", rep.Changes.Creates)
	}
	if len(rep.Changes.MarkPaid) != 1 || rep.Changes.MarkPaid[0].PaymentID != "11111111-0000-0000-0000-000000000002" {
		t.Errorf("markPaid: %+v", rep.Changes.MarkPaid)
	}
	if len(rep.RequestLines) != 3 {
		t.Errorf("requestLines len=%d, want 3: %+v", len(rep.RequestLines), rep.RequestLines)
	}
	if len(rep.Reimbursements.AlreadyReimbursed) != 1 || len(rep.Reimbursements.ToMarkPaid) != 1 {
		t.Errorf("reimbursements: %+v", rep.Reimbursements)
	}
	if rep.Reimbursements.UntouchedOtherUnpaid.Count != 1 || rep.Reimbursements.UntouchedOtherUnpaid.IDs[0] != "11111111-0000-0000-0000-000000000003" {
		t.Errorf("untouchedOtherUnpaid: %+v", rep.Reimbursements.UntouchedOtherUnpaid)
	}
	if len(rep.Duplicates) != 1 || len(rep.Skipped) != 3 || len(rep.Ambiguities) != 1 {
		t.Errorf("dup=%d skip=%d amb=%d", len(rep.Duplicates), len(rep.Skipped), len(rep.Ambiguities))
	}
	if len(rep.TotalsByCurrency) != 1 || rep.TotalsByCurrency[0].Purchases != "170.00" || rep.TotalsByCurrency[0].NetReimbursement != "170.00" || rep.TotalsByCurrency[0].AlreadyReimbursed != "15.00" || rep.TotalsByCurrency[0].ToMarkPaid != "20.00" {
		t.Errorf("totals: %+v", rep.TotalsByCurrency)
	}

	code, textOut, textErr := run(t, "reconcile", "--input", fixture)
	if code != exit.OK || textErr != "" {
		t.Fatalf("dry-run text: exit=%d stderr=%s", code, textErr)
	}
	if srv.writeCount != 0 {
		t.Fatalf("dry-run text сделал %d записей, ожидалось 0", srv.writeCount)
	}
	for _, heading := range []string{
		"1. Период", "2. Что изменится", "3. Строки заявки", "4. Возмещения",
		"5. Дубликаты", "6. Пропущено", "7. Неоднозначности", "8. Итоги",
	} {
		if !strings.Contains(textOut, heading) {
			t.Errorf("в текстовом отчёте отсутствует секция %q", heading)
		}
	}
}

func TestReconcileApplyBlockedByAmbiguities(t *testing.T) {
	tags, cps := testCatalog()
	srv := newReconcileFakeServer(t, nil, tags, cps)

	fixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-09",
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{RequestID: "REQ-2026-09", Date: "2026-09-05", Amount: "-10.00", Tag: "CloudHost"},
			{RequestID: "REQ-2026-09", Date: "2026-09-06", Amount: "-15.00"},
			{Date: "2026-09-07", Amount: "-20.00", Tag: "DNSPro"},
			{RequestID: "REQ-2026-09", Date: "2026-09-08", Amount: "25.00", Kind: "purchase", Tag: "AI Tool"},
		},
	})

	code, previewOut, _ := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK {
		t.Fatalf("preview failed: %d %s", code, previewOut)
	}
	preview := decodeReconcileReport(t, previewOut)

	code, stdout, _ := run(t, "reconcile", "--input", fixture, "--apply", "--plan-hash", preview.PlanHash, "--json")
	if code != exit.Tool {
		t.Fatalf("ожидался код %d, получено %d: %s", exit.Tool, code, stdout)
	}
	e := decode(t, stdout)
	if e.Error == nil || e.Error.Kind != "ambiguous" {
		t.Fatalf("ожидался kind=ambiguous, получено %+v", e.Error)
	}
	if !strings.Contains(e.Error.Message, "1.") || !strings.Contains(e.Error.Message, "2.") || !strings.Contains(e.Error.Message, "3.") {
		t.Errorf("сообщение об ошибке должно содержать нумерованный список неоднозначностей: %s", e.Error.Message)
	}
	if srv.writeCount != 0 {
		t.Fatalf("при наличии неоднозначностей --apply не должен писать (записей: %d)", srv.writeCount)
	}
}

func TestReconcileRequestScopeIsolationAndPlanDrift(t *testing.T) {
	tags, cps := testCatalog()
	acme := cps[0]
	existing := []api.Payment{
		{
			ID: "22222222-0000-0000-0000-000000000001", Status: "unpaid",
			Amount: "-40.00", Currency: "USD", Date: "2026-09-05 00:00:00",
			Description: strPtr("REQ-2026-09 invoice"),
			Tags:        []api.Tag{tags[0]}, Counterparties: []api.Counterparty{acme},
		},
		{
			ID: "22222222-0000-0000-0000-000000000002", Status: "unpaid",
			Amount: "-60.00", Currency: "USD", Date: "2026-09-06 00:00:00",
			Description: strPtr("REQ-2026-10 invoice"),
			Tags:        []api.Tag{tags[1]}, Counterparties: []api.Counterparty{acme},
		},
		{
			ID: "22222222-0000-0000-0000-000000000003", Status: "unpaid",
			Amount: "-75.00", Currency: "USD", Date: "2026-09-07 00:00:00",
			Description: strPtr("Unrelated unpaid"),
			Tags:        []api.Tag{tags[2]}, Counterparties: []api.Counterparty{acme},
		},
	}
	srv := newReconcileFakeServer(t, existing, tags, cps)

	fixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-09",
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{ExternalID: "OP-R9", RequestID: "REQ-2026-09", Date: "2026-09-10", Amount: "-35.00", Merchant: "CloudHost", Tag: "CloudHost"},
			{ExternalID: "OP-R10", RequestID: "REQ-2026-10", Date: "2026-09-11", Amount: "-80.00", Merchant: "DNSPro", Tag: "DNSPro"},
		},
		Reimbursements: []ReconcileReimbursement{
			{RequestID: "REQ-2026-09", PaymentID: "22222222-0000-0000-0000-000000000001"},
			{RequestID: "REQ-2026-10", PaymentID: "22222222-0000-0000-0000-000000000002"},
		},
	})

	code, stdout, _ := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK {
		t.Fatalf("preview failed: %d %s", code, stdout)
	}
	preview := decodeReconcileReport(t, stdout)

	srv.mu.Lock()
	srv.payments[0].Status = "paid"
	srv.mu.Unlock()
	code, driftOut, _ := run(t, "reconcile", "--input", fixture, "--apply", "--plan-hash", preview.PlanHash, "--json")
	if code != exit.Tool || decode(t, driftOut).Error.Kind != "conflict" {
		t.Fatalf("дрейф плана должен отказывать с кодом 2 / conflict: code=%d out=%s", code, driftOut)
	}
	if srv.writeCount != 0 {
		t.Fatalf("при дрейфе плана запись запрещена (writeCount=%d)", srv.writeCount)
	}

	srv.mu.Lock()
	srv.payments[0].Status = "unpaid"
	srv.mu.Unlock()
	code, applyOut, stderr := run(t, "reconcile", "--input", fixture, "--apply", "--plan-hash", preview.PlanHash, "--json")
	if code != exit.OK {
		t.Fatalf("apply failed: code=%d stderr=%s out=%s", code, stderr, applyOut)
	}
	applied := decodeReconcileReport(t, applyOut)
	if !applied.Applied || applied.Mode != "apply" {
		t.Fatalf("ожидался applied=true: %+v", applied)
	}
	if len(srv.createCalls) != 1 || srv.createCalls[0].Status != "unpaid" || srv.createCalls[0].Amount != "-35.00" {
		t.Errorf("создано не то: %+v", srv.createCalls)
	}
	if len(srv.bulkCalls) != 1 || len(srv.bulkCalls[0].IDs) != 1 || srv.bulkCalls[0].IDs[0] != "22222222-0000-0000-0000-000000000001" {
		t.Errorf("bulk-status вызван не с теми ID: %+v", srv.bulkCalls)
	}
	if srv.statusOf("22222222-0000-0000-0000-000000000001") != "paid" {
		t.Error("платёж REQ-2026-09 не переведён в paid")
	}
	if srv.statusOf("22222222-0000-0000-0000-000000000002") != "unpaid" || srv.statusOf("22222222-0000-0000-0000-000000000003") != "unpaid" {
		t.Error("платежи других заявок не должны быть затронуты")
	}
}

func TestReconcileRerunIdempotency(t *testing.T) {
	tags, cps := testCatalog()
	acme := cps[0]
	existing := []api.Payment{
		{
			ID: "33333333-0000-0000-0000-000000000001", Status: "unpaid",
			Amount: "-75.00", Currency: "USD", Date: "2026-09-02 00:00:00",
			Description: strPtr("Prior invoice"),
			Tags:        []api.Tag{tags[0]}, Counterparties: []api.Counterparty{acme},
		},
	}
	srv := newReconcileFakeServer(t, existing, tags, cps)

	fixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-09",
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{ExternalID: "IDEMP-1", RequestID: "REQ-2026-09", Date: "2026-09-05", Amount: "-100.00", Merchant: "CloudHost", Tag: "CloudHost"},
			{ExternalID: "IDEMP-2", RequestID: "REQ-2026-09", Date: "2026-09-06", Amount: "20.00", Kind: "refund", Merchant: "CloudHost", Tag: "CloudHost"},
			{RequestID: "REQ-2026-09", Date: "2026-09-07", Amount: "-3.50", Kind: "fx_diff", Tag: "Комиссия"},
			{RequestID: "REQ-2026-09", Date: "2026-09-08", Amount: "-40.00", Kind: "reimbursed", Merchant: "AI Tool"},
		},
		Reimbursements: []ReconcileReimbursement{
			{RequestID: "REQ-2026-09", PaymentID: "33333333"},
		},
	})

	code, previewOut1, _ := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK {
		t.Fatalf("preview 1 failed: %d %s", code, previewOut1)
	}
	p1 := decodeReconcileReport(t, previewOut1)

	code, out1, stderr := run(t, "reconcile", "--input", fixture, "--apply", "--plan-hash", p1.PlanHash, "--json")
	if code != exit.OK {
		t.Fatalf("run 1 failed: %d %s %s", code, stderr, out1)
	}
	r1 := decodeReconcileReport(t, out1)
	if len(r1.Changes.Creates) != 3 || len(r1.Changes.MarkPaid) != 1 {
		t.Fatalf("run 1 changes: creates=%d markPaid=%d", len(r1.Changes.Creates), len(r1.Changes.MarkPaid))
	}
	if r1.Changes.Creates[2].Description != defaultFxDiffDescription {
		t.Errorf("fx_diff default description = %q, want %q", r1.Changes.Creates[2].Description, defaultFxDiffDescription)
	}

	srv.resetCounts()
	code, out2, _ := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK || srv.writeCount != 0 {
		t.Fatalf("run 2 failed: code=%d writes=%d", code, srv.writeCount)
	}
	r2 := decodeReconcileReport(t, out2)
	if len(r2.Changes.Creates) != 0 || len(r2.Changes.MarkPaid) != 0 {
		t.Fatalf("run 2 должен планировать 0 изменений: creates=%d markPaid=%d", len(r2.Changes.Creates), len(r2.Changes.MarkPaid))
	}
	if len(r2.Duplicates) != 3 {
		t.Errorf("run 2 duplicates=%d, want 3", len(r2.Duplicates))
	}
	if len(r2.Reimbursements.AlreadyReimbursed) != 2 {
		t.Errorf("run 2 alreadyReimbursed=%d, want 2 (reimbursed op + settled payment)", len(r2.Reimbursements.AlreadyReimbursed))
	}
	t1, t2 := r1.TotalsByCurrency[0], r2.TotalsByCurrency[0]
	if t1.Purchases != t2.Purchases || t1.Refunds != t2.Refunds || t1.NetReimbursement != t2.NetReimbursement || t1.FxDiff != t2.FxDiff {
		t.Errorf("итоги по заявке разошлись между run 1 (%+v) и run 2 (%+v)", t1, t2)
	}

	srv.resetCounts()
	code, out3, _ := run(t, "reconcile", "--input", fixture, "--apply", "--plan-hash", r2.PlanHash, "--json")
	if code != exit.OK || srv.writeCount != 0 {
		t.Fatalf("run 3 должен быть no-op: code=%d writes=%d", code, srv.writeCount)
	}
	r3 := decodeReconcileReport(t, out3)
	if len(r3.Changes.Creates) != 0 || len(r3.Changes.MarkPaid) != 0 || r3.TotalsByCurrency[0] != t2 {
		t.Errorf("run 3 разошёлся с run 2: %+v vs %+v", r3.TotalsByCurrency[0], t2)
	}
}

func TestReconcileAccountingAndDuplicateEdgeCases(t *testing.T) {
	tags, cps := testCatalog()
	acme := cps[0]
	existing := []api.Payment{
		{
			ID: "44444444-0000-0000-0000-000000000001", Status: "unpaid",
			Amount: "-19.99", Currency: "USD", Date: "2026-09-12 00:00:00",
			Description:    strPtr("Near dup candidate"),
			Tags:           []api.Tag{tags[1]},
			Counterparties: []api.Counterparty{acme},
		},
	}
	srv := newReconcileFakeServer(t, existing, tags, cps)

	fixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-09",
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{ExternalID: "MATH-1", RequestID: "REQ-2026-09", Date: "2026-09-02", Amount: "-0.10", Tag: "CloudHost"},
			{ExternalID: "MATH-2", RequestID: "REQ-2026-09", Date: "2026-09-02", Amount: "-0.20", Tag: "CloudHost"},
			{ExternalID: "REF-1", RequestID: "REQ-2026-09", Date: "2026-09-03", Amount: "0.05", Kind: "refund", Tag: "CloudHost"},
			{ExternalID: "FX-1", RequestID: "REQ-2026-09", Date: "2026-09-03", Amount: "-1.25", Kind: "fx_diff", Tag: "Комиссия"},
			{ExternalID: "SAME-A", RequestID: "REQ-2026-09", Date: "2026-09-10", Amount: "-5.00", Tag: "AI Tool"},
			{ExternalID: "SAME-B", RequestID: "REQ-2026-09", Date: "2026-09-10", Amount: "-5.00", Tag: "AI Tool"},
			{ExternalID: "SAME-A", RequestID: "REQ-2026-09", Date: "2026-09-10", Amount: "-5.00", Tag: "AI Tool"},
			{RequestID: "REQ-2026-09", Date: "2026-09-11", Amount: "-7.00", Tag: "DNSPro"},
			{RequestID: "REQ-2026-09", Date: "2026-09-11", Amount: "-7.00", Tag: "DNSPro"},
			{RequestID: "REQ-2026-09", Date: "2026-09-12", Amount: "-19.99", Tag: "CloudHost"},
			{RequestID: "REQ-2026-09", Date: "2026-08-31", Amount: "-10.00", Tag: "CloudHost"},
			{RequestID: "REQ-2026-09", Date: "2026-09-15", PostedDate: "HOLD", Amount: "-10.00", Tag: "CloudHost"},
		},
	})

	code, stdout, stderr := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK {
		t.Fatalf("preview failed: %d %s %s", code, stderr, stdout)
	}
	if srv.writeCount != 0 {
		t.Fatalf("preview made %d writes", srv.writeCount)
	}
	rep := decodeReconcileReport(t, stdout)

	if len(rep.Changes.Creates) != 6 {
		t.Fatalf("ожидалось 6 creates (2 math + 1 refund + 1 fx + 2 same-day with distinct extID), получено %d", len(rep.Changes.Creates))
	}
	tot := rep.TotalsByCurrency[0]
	if tot.Purchases != "10.30" || tot.Refunds != "0.05" || tot.NetReimbursement != "10.25" || tot.FxDiff != "-1.25" {
		t.Errorf("неверная точная арифметика итогов: %+v", tot)
	}

	ambReasons := map[string]int{}
	for _, a := range rep.Ambiguities {
		ambReasons[a.Reason]++
	}
	if ambReasons["possible_batch_duplicate"] != 2 || ambReasons["near_duplicate"] != 1 {
		t.Errorf("неожиданные причины ambiguities: %+v", ambReasons)
	}

	skipReasons := map[string]int{}
	for _, s := range rep.Skipped {
		skipReasons[s.Reason]++
	}
	if skipReasons["duplicate_in_batch"] != 1 || skipReasons["out_of_period"] != 1 || skipReasons["hold"] != 1 {
		t.Errorf("неожиданные причины skipped: %+v", skipReasons)
	}
}

func TestReconcilePartialApplyPreservesState(t *testing.T) {
	tags, cps := testCatalog()
	acme := cps[0]
	existing := []api.Payment{
		{
			ID: "55555555-0000-0000-0000-000000000001", Status: "unpaid",
			Amount: "-30.00", Currency: "USD", Date: "2026-09-02 00:00:00",
			Description: strPtr("Pending reimbursement"),
			Tags:        []api.Tag{tags[0]}, Counterparties: []api.Counterparty{acme},
		},
	}
	srv := newReconcileFakeServer(t, existing, tags, cps)
	srv.failPostAt = 2

	fixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-09",
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{ExternalID: "PART-1", RequestID: "REQ-2026-09", Date: "2026-09-05", Amount: "-11.00", Tag: "CloudHost"},
			{ExternalID: "PART-2", RequestID: "REQ-2026-09", Date: "2026-09-06", Amount: "-12.00", Tag: "DNSPro"},
			{ExternalID: "PART-3", RequestID: "REQ-2026-09", Date: "2026-09-07", Amount: "-13.00", Tag: "AI Tool"},
		},
		Reimbursements: []ReconcileReimbursement{
			{RequestID: "REQ-2026-09", PaymentID: "55555555-0000-0000-0000-000000000001"},
		},
	})

	code, previewBefore, _ := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK {
		t.Fatalf("preview before partial apply failed: %d %s", code, previewBefore)
	}
	planBefore := decodeReconcileReport(t, previewBefore)

	code, stdout, _ := run(t, "reconcile", "--input", fixture, "--apply", "--plan-hash", planBefore.PlanHash, "--json")
	if code != exit.NotApplied {
		t.Fatalf("ожидался код %d, получено %d: %s", exit.NotApplied, code, stdout)
	}
	e := decode(t, stdout)
	if e.Error == nil || e.Error.Kind != "api" {
		t.Fatalf("ожидался kind=api, получено %+v", e.Error)
	}
	if len(srv.createCalls) != 2 || len(srv.bulkCalls) != 0 {
		t.Fatalf("при сбое на 2-м POST не должно быть дальнейших записей: posts=%d bulk=%d", len(srv.createCalls), len(srv.bulkCalls))
	}

	var rep ReconcileReport
	if err := json.Unmarshal(e.Data, &rep); err != nil {
		t.Fatalf("partial report data missing: %v", err)
	}
	if rep.ApplyResult == nil || !rep.ApplyResult.Partial {
		t.Fatalf("ожидался ApplyResult.Partial=true: %+v", rep.ApplyResult)
	}
	if len(rep.ApplyResult.ConfirmedCreates) != 1 || rep.ApplyResult.ConfirmedCreates[0].CreatedID == "" ||
		len(rep.ApplyResult.UnknownCreates) != 1 || rep.ApplyResult.UnknownCreates[0].ExternalID != "PART-2" ||
		len(rep.ApplyResult.NotStartedCreates) != 1 || rep.ApplyResult.NotStartedCreates[0].ExternalID != "PART-3" ||
		len(rep.ApplyResult.NotStartedMarkPaid) != 1 {
		t.Errorf("неверное разбиение частичного результата: %+v", rep.ApplyResult)
	}

	srv.failPostAt = 0
	srv.resetCounts()
	code, previewOut, _ := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK || srv.writeCount != 0 {
		t.Fatalf("повторное превью упало: code=%d writes=%d", code, srv.writeCount)
	}
	preview := decodeReconcileReport(t, previewOut)
	if len(preview.Duplicates) != 1 || len(preview.Changes.Creates) != 2 || len(preview.Changes.MarkPaid) != 1 {
		t.Errorf("повторное превью после частичного сбоя должно исключить PART-1: dup=%d creates=%d markPaid=%d",
			len(preview.Duplicates), len(preview.Changes.Creates), len(preview.Changes.MarkPaid))
	}
}

func TestReconcileApplyRequiresPlanHash(t *testing.T) {
	tags, cps := testCatalog()
	srv := newReconcileFakeServer(t, nil, tags, cps)

	fixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-09",
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{RequestID: "REQ-2026-09", Date: "2026-09-05", Amount: "-10.00", Tag: "CloudHost"},
		},
	})

	code, stdout, _ := run(t, "reconcile", "--input", fixture, "--apply", "--json")
	if code != exit.Tool {
		t.Fatalf("ожидался код %d, получено %d: %s", exit.Tool, code, stdout)
	}
	e := decode(t, stdout)
	if e.Error == nil || e.Error.Kind != "usage" {
		t.Fatalf("ожидался kind=usage, получено %+v", e.Error)
	}
	if srv.writeCount != 0 {
		t.Fatalf("--apply без --plan-hash не должен писать (writeCount=%d)", srv.writeCount)
	}
}

func TestReconcileRequiresRequestForReimbursementsAndRowScopes(t *testing.T) {
	tags, cps := testCatalog()
	srv := newReconcileFakeServer(t, nil, tags, cps)

	reimbFixture := writeReconcileFixture(t, ReconcileInput{
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Reimbursements: []ReconcileReimbursement{
			{PaymentID: "66666666-0000-0000-0000-000000000001"},
		},
	})
	code, stdout, _ := run(t, "reconcile", "--input", reimbFixture, "--json")
	if code != exit.Tool || decode(t, stdout).Error.Kind != "usage" {
		t.Fatalf("reimbursements без заявки должны отказывать с usage: code=%d out=%s", code, stdout)
	}

	rowReqFixture := writeReconcileFixture(t, ReconcileInput{
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{RequestID: "REQ-2026-09", Date: "2026-09-05", Amount: "-10.00", Tag: "CloudHost"},
		},
	})
	code, stdout, _ = run(t, "reconcile", "--input", rowReqFixture, "--json")
	if code != exit.Tool || decode(t, stdout).Error.Kind != "usage" {
		t.Fatalf("per-row requestId без выбранной заявки должен отказывать с usage: code=%d out=%s", code, stdout)
	}
	if srv.writeCount != 0 {
		t.Fatalf("ожидалось 0 записей, получено %d", srv.writeCount)
	}
}

func TestReconcileReimbursementGuardsAndNoDoubleCount(t *testing.T) {
	tags, cps := testCatalog()
	acme, beta := cps[0], cps[1]
	existing := []api.Payment{
		{
			ID: "77777777-0000-0000-0000-000000000001", Status: "unpaid",
			Amount: "-25.00", Currency: "USD", Date: "2026-09-03 00:00:00",
			Description: strPtr("Beta invoice"),
			Tags:        []api.Tag{tags[0]}, Counterparties: []api.Counterparty{beta},
		},
		{
			ID: "77777777-0000-0000-0000-000000000002", Status: "unpaid",
			Amount: "-45.00", Currency: "USD", Date: "2026-09-04 00:00:00",
			Description: strPtr("CloudHost [EXT-CONFLICT]"),
			Tags:        []api.Tag{tags[0]}, Counterparties: []api.Counterparty{acme},
		},
		{
			ID: "77777777-0000-0000-0000-000000000003", Status: "paid",
			Amount: "-30.00", Currency: "USD", Date: "2026-09-05 00:00:00",
			Description: strPtr("AI Tool [EXT-REIMB]"),
			Tags:        []api.Tag{tags[2]}, Counterparties: []api.Counterparty{acme},
		},
	}
	srv := newReconcileFakeServer(t, existing, tags, cps)

	fixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-09",
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{ExternalID: "EXT-CONFLICT", RequestID: "REQ-2026-09", Date: "2026-09-04", Amount: "-45.00", Tag: "CloudHost"},
			{ExternalID: "EXT-REIMB", RequestID: "REQ-2026-09", Date: "2026-09-05", Amount: "-30.00", Kind: "reimbursed"},
			{ExternalID: "EXT-REIMB", RequestID: "REQ-2026-09", Date: "2026-09-05", Amount: "-30.00", Kind: "reimbursed"},
			{RequestID: "REQ-2026-09", Date: "2026-09-06", Amount: "12.00", Kind: "reimbursed"},
		},
		Reimbursements: []ReconcileReimbursement{
			{RequestID: "REQ-2026-09", PaymentID: "77777777-0000-0000-0000-000000000001"},
			{RequestID: "REQ-2026-09", PaymentID: "77777777-0000-0000-0000-000000000002"},
			{RequestID: "REQ-2026-09", PaymentID: "77777777-0000-0000-0000-000000000003"},
		},
	})

	code, stdout, stderr := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK {
		t.Fatalf("preview failed: code=%d stderr=%s out=%s", code, stderr, stdout)
	}
	if srv.writeCount != 0 {
		t.Fatalf("preview wrote %d times", srv.writeCount)
	}
	rep := decodeReconcileReport(t, stdout)

	if len(rep.Changes.MarkPaid) != 0 {
		t.Errorf("ни один конфликтный платёж не должен попасть в markPaid: %+v", rep.Changes.MarkPaid)
	}

	ambReasons := map[string]int{}
	for _, a := range rep.Ambiguities {
		ambReasons[a.Reason]++
	}
	if ambReasons["counterparty_mismatch"] != 1 ||
		ambReasons["operation_and_reimbursement_conflict"] != 1 ||
		ambReasons["sign_mismatch"] != 1 {
		t.Errorf("неожиданные причины ambiguities: %+v", ambReasons)
	}

	if len(rep.TotalsByCurrency) != 1 || rep.TotalsByCurrency[0].AlreadyReimbursed != "30.00" || rep.TotalsByCurrency[0].Purchases != "45.00" {
		t.Errorf("alreadyReimbursed не должен удваиваться при дубле externalId или пересечении с reimbursements: %+v", rep.TotalsByCurrency)
	}
	if len(rep.Reimbursements.AlreadyReimbursed) != 1 || rep.Summary.AlreadyReimbursed != 1 {
		t.Errorf("один и тот же paid-платёж не должен дублироваться в Reimbursements.AlreadyReimbursed: len=%d summary=%d",
			len(rep.Reimbursements.AlreadyReimbursed), rep.Summary.AlreadyReimbursed)
	}
}

func TestReconcileReviewRegressions(t *testing.T) {
	tags, cps := testCatalog()
	acme, beta := cps[0], cps[1]
	existing := []api.Payment{
		{
			ID: "88888888-0000-0000-0000-000000000001", Status: "unpaid",
			Amount: "-20.00", Currency: "USD", Date: "2026-09-05 00:00:00",
			Description: strPtr("CloudHost [EXT-UNPAID-REIMB]"),
			Tags:        []api.Tag{tags[0]}, Counterparties: []api.Counterparty{acme},
		},
		{
			ID: "88888888-0000-0000-0000-000000000002", Status: "unpaid",
			Amount: "-55.00", Currency: "USD", Date: "2026-09-06 00:00:00",
			Description: strPtr("Beta Cloud [EXT-OTHER-CP]"),
			Tags:        []api.Tag{tags[0]}, Counterparties: []api.Counterparty{beta},
		},
		{
			ID: "88888888-0000-0000-0000-000000000003", Status: "unpaid",
			Amount: "-15.00", Currency: "USD", Date: "2026-09-07 00:00:00",
			Description: strPtr("Acme DNS"),
			Tags:        []api.Tag{tags[1]}, Counterparties: []api.Counterparty{acme},
		},
		{
			ID: "88888888-0000-0000-0000-000000000004", Status: "paid",
			Amount: "-3.25", Currency: "USD", Date: "2026-09-08 00:00:00",
			Description: strPtr("Комиссия — курсовая разница [EXT-FX-PAID]"),
			Tags:        []api.Tag{tags[3]}, Counterparties: []api.Counterparty{acme},
		},
	}
	srv := newReconcileFakeServer(t, existing, tags, cps)

	fixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-09",
		Period:       ReconcilePeriodInput{From: "2026-09-01", To: "2026-09-30"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
		Operations: []ReconcileOperation{
			{ExternalID: "EXT-UNPAID-REIMB", RequestID: "REQ-2026-09", Date: "2026-09-05", Amount: "-20.00", Kind: "reimbursed"},
			{ExternalID: "EXT-OTHER-CP", RequestID: "REQ-2026-09", Date: "2026-09-06", Amount: "-55.00", Tag: "CloudHost"},
			{ExternalID: "EXT-FX-PAID", RequestID: "REQ-2026-09", Date: "2026-09-08", Amount: "-3.25", Kind: "fx_diff", Tag: "Комиссия"},
		},
		Reimbursements: []ReconcileReimbursement{
			{RequestID: "REQ-2026-09", PaymentID: "88888888-0000-0000-0000-000000000003", Counterparty: "Beta LLC"},
			{RequestID: "REQ-2026-09", PaymentID: "88888888-0000-0000-0000-000000000003", Tag: "CloudHost"},
		},
	})

	code, stdout, stderr := run(t, "reconcile", "--input", fixture, "--json")
	if code != exit.OK {
		t.Fatalf("preview failed: code=%d stderr=%s out=%s", code, stderr, stdout)
	}
	if srv.writeCount != 0 {
		t.Fatalf("preview wrote %d times", srv.writeCount)
	}
	rep := decodeReconcileReport(t, stdout)

	ambReasons := map[string]int{}
	for _, a := range rep.Ambiguities {
		ambReasons[a.Reason]++
	}
	if ambReasons["status_mismatch"] != 1 || ambReasons["counterparty_mismatch"] != 2 || ambReasons["tag_mismatch"] != 1 {
		t.Errorf("неожиданные ambiguities (ожидались status_mismatch=1, counterparty_mismatch=2, tag_mismatch=1): %+v", ambReasons)
	}
	if len(rep.Reimbursements.AlreadyReimbursed) != 0 {
		t.Errorf("paid fx_diff и невалидный reimbursed не должны попадать в AlreadyReimbursed: %+v", rep.Reimbursements.AlreadyReimbursed)
	}
	if len(rep.TotalsByCurrency) != 1 || rep.TotalsByCurrency[0].FxDiff != "-3.25" || rep.TotalsByCurrency[0].AlreadyReimbursed != "0.00" || rep.TotalsByCurrency[0].NetReimbursement != "0.00" {
		t.Errorf("paid fx_diff должен учитываться только в fxDiff: %+v", rep.TotalsByCurrency)
	}

	histFixture := writeReconcileFixture(t, ReconcileInput{
		RequestID:    "REQ-2026-08",
		Period:       ReconcilePeriodInput{From: "2026-08-01", To: "2026-08-31"},
		Counterparty: "Acme Corp",
		Currency:     "USD",
	})
	code, histOut, _ := run(t, "reconcile", "--input", histFixture, "--json")
	if code != exit.OK {
		t.Fatalf("historical preview failed: %d %s", code, histOut)
	}
	histRep := decodeReconcileReport(t, histOut)
	if histRep.Period.OverlapWithExisting {
		t.Errorf("исторический период до существующих платежей не должен давать overlapWithExisting=true: %+v", histRep.Period)
	}
}
