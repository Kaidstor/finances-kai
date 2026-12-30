package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBearerAndEnvelope(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    map[string]string{"id": "u1", "email": "a@b.c", "defaultCurrency": "RUB"},
		})
	}))
	defer srv.Close()

	user, err := New(srv.URL, "tok123").Me(context.Background())
	if err != nil {
		t.Fatalf("Me: %v", err)
	}
	if gotAuth != "Bearer tok123" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if user.Email != "a@b.c" || user.DefaultCurrency != "RUB" {
		t.Errorf("распарсили не то: %+v", user)
	}
}

func TestUnauthorizedIsTyped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "Unauthorized"})
	}))
	defer srv.Close()

	_, err := New(srv.URL, "bad").Me(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("ожидался ErrUnauthorized, получено %v", err)
	}
}

// Ошибка внутри конверта приходит с кодом 200 — без разбора success клиент
// принял бы её за успех и вернул пустые данные.
func TestEnvelopeErrorOn200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "Validation error"})
	}))
	defer srv.Close()

	_, err := New(srv.URL, "t").Payments(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Validation error") {
		t.Fatalf("ожидалась ошибка валидации, получено %v", err)
	}
}

// Перед приложением стоит traefik: его страница ошибки — HTML, и клиент должен
// сказать это прямо, а не «unexpected character».
func TestNonJSONResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte("<html><body>502 Bad Gateway</body></html>"))
	}))
	defer srv.Close()

	_, err := New(srv.URL, "t").Payments(context.Background())
	if err == nil || !strings.Contains(err.Error(), "а не JSON") {
		t.Fatalf("ожидалось сообщение про не-JSON, получено %v", err)
	}
}

func TestCreatePaymentBody(t *testing.T) {
	var body CreatePayment
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/payments" {
			t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&body)
		json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    map[string]string{"id": "p1", "amount": "-250", "currency": "RUB"},
		})
	}))
	defer srv.Close()

	desc := "кофе"
	_, err := New(srv.URL, "t").CreatePayment(context.Background(), CreatePayment{
		Status: "paid", Amount: "-250", Currency: "RUB", Date: "2026-07-15",
		Description: &desc, TagIDs: []string{"t1"},
	})
	if err != nil {
		t.Fatalf("CreatePayment: %v", err)
	}
	if body.Amount != "-250" || body.Date != "2026-07-15" || body.Status != "paid" {
		t.Errorf("сервер получил не то: %+v", body)
	}
	if body.Description == nil || *body.Description != "кофе" {
		t.Errorf("описание не доехало: %+v", body.Description)
	}
	if len(body.TagIDs) != 1 || body.TagIDs[0] != "t1" {
		t.Errorf("теги не доехали: %+v", body.TagIDs)
	}
}

func TestExportFilename(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("from"); got != "2026-01-01" {
			t.Errorf("from = %q", got)
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="invoices_01.01.2026-31.03.2026.zip"`)
		w.Write([]byte("PK\x03\x04zip"))
	}))
	defer srv.Close()

	data, name, err := New(srv.URL, "t").Export(context.Background(),
		map[string][]string{"from": {"2026-01-01"}})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if name != "invoices_01.01.2026-31.03.2026.zip" {
		t.Errorf("имя файла = %q", name)
	}
	if !strings.HasPrefix(string(data), "PK") {
		t.Errorf("содержимое не похоже на zip: %q", data)
	}
}

// Экспорт возвращает 404 «платежей не найдено» конвертом, а не zip-ом.
func TestExportErrorEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]any{
			"success": false, "error": "Платежей за указанный период не найдено",
		})
	}))
	defer srv.Close()

	_, _, err := New(srv.URL, "t").Export(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "не найдено") {
		t.Fatalf("ожидалась ошибка сервера, получено %v", err)
	}
}

func TestBulkUpdatePaymentStatus(t *testing.T) {
	var calls []BulkStatusRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/payments/bulk-status" {
			t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
		}
		var req BulkStatusRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode body: %v", err)
		}
		calls = append(calls, req)
		json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    BulkStatusResponse{UpdatedIDs: req.IDs, Status: req.Status},
		})
	}))
	defer srv.Close()

	ids := make([]string, bulkStatusChunkLimit+1)
	for i := range ids {
		ids[i] = "p-" + strings.Repeat("0", 4)
	}
	ids[0] = "p-first"
	ids[len(ids)-1] = "p-last"

	resp, err := New(srv.URL, "t").BulkUpdatePaymentStatus(context.Background(), ids, "paid")
	if err != nil {
		t.Fatalf("BulkUpdatePaymentStatus: %v", err)
	}
	if len(calls) != 2 || len(calls[0].IDs) != bulkStatusChunkLimit || len(calls[1].IDs) != 1 {
		t.Fatalf("ожидалось 2 чанка (%d + 1), получено %d", bulkStatusChunkLimit, len(calls))
	}
	if calls[0].Status != "paid" || calls[1].Status != "paid" || calls[1].IDs[0] != "p-last" {
		t.Errorf("неожиданное тело чанков: %+v / %+v", calls[0].Status, calls[1])
	}
	if resp.Status != "paid" || len(resp.UpdatedIDs) != len(ids) || resp.UpdatedIDs[0] != "p-first" || resp.UpdatedIDs[len(resp.UpdatedIDs)-1] != "p-last" {
		t.Errorf("неожиданный ответ: status=%q len=%d", resp.Status, len(resp.UpdatedIDs))
	}
}

func TestBulkUpdatePaymentStatusPartialFailure(t *testing.T) {
	attempt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt++
		var req BulkStatusRequest
		json.NewDecoder(r.Body).Decode(&req)
		if attempt == 2 {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "chunk 2 failed"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    BulkStatusResponse{UpdatedIDs: req.IDs, Status: req.Status},
		})
	}))
	defer srv.Close()

	ids := make([]string, bulkStatusChunkLimit*2+1)
	for i := range ids {
		ids[i] = "p-" + strings.Repeat("x", 4)
	}
	ids[0] = "p-c1-first"
	ids[bulkStatusChunkLimit] = "p-c2-first"
	ids[len(ids)-1] = "p-c3-last"

	resp, err := New(srv.URL, "t").BulkUpdatePaymentStatus(context.Background(), ids, "paid")
	if err == nil {
		t.Fatal("ожидалась ошибка на втором чанке")
	}
	if len(resp.UpdatedIDs) != bulkStatusChunkLimit || resp.UpdatedIDs[0] != "p-c1-first" {
		t.Errorf("подтверждённые ID первого чанка потеряны: len=%d", len(resp.UpdatedIDs))
	}
	var partial *BulkStatusPartialError
	if !errors.As(err, &partial) {
		t.Fatalf("ожидался BulkStatusPartialError, получено %T: %v", err, err)
	}
	if len(partial.ConfirmedIDs) != bulkStatusChunkLimit ||
		len(partial.UnknownIDs) != bulkStatusChunkLimit || partial.UnknownIDs[0] != "p-c2-first" ||
		len(partial.NotStartedIDs) != 1 || partial.NotStartedIDs[0] != "p-c3-last" {
		t.Errorf("разбиение частичного отказа неверное: confirmed=%d unknown=%d notStarted=%d",
			len(partial.ConfirmedIDs), len(partial.UnknownIDs), len(partial.NotStartedIDs))
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusInternalServerError {
		t.Errorf("Unwrap должен сохранять исходную *api.Error: %v", err)
	}
}

func TestBulkUpdatePaymentStatusPreservesPriorUnconfirmedOnChunkError(t *testing.T) {
	attempt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt++
		var req BulkStatusRequest
		json.NewDecoder(r.Body).Decode(&req)
		if attempt == 1 {
			json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    BulkStatusResponse{UpdatedIDs: req.IDs[1:], Status: req.Status},
			})
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "chunk 2 failed"})
	}))
	defer srv.Close()

	ids := make([]string, bulkStatusChunkLimit+1)
	for i := range ids {
		ids[i] = "p-mid"
	}
	ids[0] = "p-omitted-in-c1"
	ids[len(ids)-1] = "p-c2-only"

	resp, err := New(srv.URL, "t").BulkUpdatePaymentStatus(context.Background(), ids, "paid")
	if err == nil {
		t.Fatal("ожидалась ошибка на втором чанке")
	}
	var partial *BulkStatusPartialError
	if !errors.As(err, &partial) {
		t.Fatalf("ожидался BulkStatusPartialError, получено %T", err)
	}
	if len(resp.UpdatedIDs) != bulkStatusChunkLimit-1 || len(partial.ConfirmedIDs) != bulkStatusChunkLimit-1 {
		t.Errorf("confirmed=%d, want %d", len(partial.ConfirmedIDs), bulkStatusChunkLimit-1)
	}
	if len(partial.UnknownIDs) != 2 || partial.UnknownIDs[0] != "p-omitted-in-c1" || partial.UnknownIDs[1] != "p-c2-only" {
		t.Errorf("пропущенный сервером ID из 1-го чанка потерян из UnknownIDs: %v", partial.UnknownIDs)
	}
}
