package tests

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	syncengine "github.com/adhes14/personal-finance-backend/internal/sync"
)

func registerTestUser(t testing.TB, env *testEnv, email string) (uuid.UUID, string) {
	t.Helper()
	rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/register", map[string]string{
		"email":         email,
		"password":      "Phase5StrongPass!",
		"base_currency": "BOB",
	}, "", nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("register %s failed: %d %s", email, rr.Code, rr.Body.String())
	}
	var resp struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID uuid.UUID `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal register %s: %v", email, err)
	}
	return resp.User.ID, resp.AccessToken
}

func doSync(t testing.TB, env *testEnv, token string, req syncengine.SyncRequest) syncengine.SyncResponse {
	t.Helper()
	rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", req, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("sync failed: %d %s", rr.Code, rr.Body.String())
	}
	var resp syncengine.SyncResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal sync response: %v", err)
	}
	return resp
}

func TestPhase5MultiDeviceLWWAndBatchReconnect(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	userID, token := registerTestUser(t, env, "phase5-lww@example.com")

	baseTime := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	accountID := uuid.New()
	txID := uuid.New()

	// Device A seeds initial account + transaction.
	initialResp := doSync(t, env, token, syncengine.SyncRequest{
		LastSyncedAt: nil,
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{{
				ID:             accountID,
				UserID:         userID,
				Name:           "Initial Bank",
				Type:           "bank",
				CurrencyUnit:   "BOB",
				Precision:      2,
				InitialBalance: "1000.00",
				CreatedAt:      baseTime,
				UpdatedAt:      baseTime,
			}},
			Transactions: []syncengine.Transaction{{
				ID:                 txID,
				UserID:             userID,
				Type:               "expense",
				AccountID:          accountID,
				Amount:             "50.00",
				FrozenExchangeRate: "1",
				TransactionDate:    baseTime,
				Note:               "Initial Lunch",
				CreatedAt:          baseTime,
				UpdatedAt:          baseTime,
			}},
		},
	})
	if initialResp.Stats.PushedAccepted != 2 {
		t.Fatalf("expected 2 accepted records, got %+v", initialResp.Stats)
	}

	// Device B edits account LATER (09:05) than Device A (09:01) -> Device B wins.
	// Device A soft-deletes transaction LATER (09:10) than Device B edits (09:02) -> tombstone wins.
	tAEdit := baseTime.Add(61 * time.Minute)
	tBEditTx := baseTime.Add(62 * time.Minute)
	tBEditAcc := baseTime.Add(65 * time.Minute)
	tADelTx := baseTime.Add(70 * time.Minute)

	doSync(t, env, token, syncengine.SyncRequest{
		LastSyncedAt: &initialResp.ServerTime,
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{{
				ID:             accountID,
				UserID:         userID,
				Name:           "Device A Older",
				Type:           "bank",
				CurrencyUnit:   "BOB",
				Precision:      2,
				InitialBalance: "1000.00",
				CreatedAt:      baseTime,
				UpdatedAt:      tAEdit,
			}},
			Transactions: []syncengine.Transaction{{
				ID:                 txID,
				UserID:             userID,
				Type:               "expense",
				AccountID:          accountID,
				Amount:             "50.00",
				FrozenExchangeRate: "1",
				TransactionDate:    baseTime,
				Note:               "Initial Lunch",
				CreatedAt:          baseTime,
				UpdatedAt:          tADelTx,
				DeletedAt:          &tADelTx,
			}},
		},
	})

	respB := doSync(t, env, token, syncengine.SyncRequest{
		LastSyncedAt: &initialResp.ServerTime,
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{{
				ID:             accountID,
				UserID:         userID,
				Name:           "Device B Newer",
				Type:           "bank",
				CurrencyUnit:   "BOB",
				Precision:      2,
				InitialBalance: "1000.00",
				CreatedAt:      baseTime,
				UpdatedAt:      tBEditAcc,
			}},
			Transactions: []syncengine.Transaction{{
				ID:                 txID,
				UserID:             userID,
				Type:               "expense",
				AccountID:          accountID,
				Amount:             "55.00",
				FrozenExchangeRate: "1",
				TransactionDate:    baseTime,
				Note:               "Device B Stale Update",
				CreatedAt:          baseTime,
				UpdatedAt:          tBEditTx,
			}},
		},
	})
	if respB.Stats.PushedAccepted != 1 || respB.Stats.PushedIgnored != 1 {
		t.Fatalf("expected 1 accepted (newer account) and 1 ignored (stale tx), got %+v", respB.Stats)
	}

	// Fresh device pulling full state must observe converged LWW winners.
	fullPull := doSync(t, env, token, syncengine.SyncRequest{LastSyncedAt: nil})
	var foundAcc *syncengine.Account
	for i := range fullPull.Pull.Accounts {
		if fullPull.Pull.Accounts[i].ID == accountID {
			foundAcc = &fullPull.Pull.Accounts[i]
		}
	}
	if foundAcc == nil || foundAcc.Name != "Device B Newer" {
		t.Fatalf("expected account name 'Device B Newer', got %+v", foundAcc)
	}

	var foundTx *syncengine.Transaction
	for i := range fullPull.Pull.Transactions {
		if fullPull.Pull.Transactions[i].ID == txID {
			foundTx = &fullPull.Pull.Transactions[i]
		}
	}
	if foundTx == nil || foundTx.DeletedAt == nil {
		t.Fatalf("expected soft-deleted tombstone to win, got %+v", foundTx)
	}

	// Large offline reconnect batch: 200 transactions in one POST /api/v1/sync.
	batchTxs := make([]syncengine.Transaction, 200)
	batchTime := baseTime.Add(2 * time.Hour)
	for i := 0; i < len(batchTxs); i++ {
		batchTxs[i] = syncengine.Transaction{
			ID:                 uuid.New(),
			UserID:             userID,
			Type:               "expense",
			AccountID:          accountID,
			Amount:             fmt.Sprintf("%d.00", (i%50)+1),
			FrozenExchangeRate: "1",
			TransactionDate:    batchTime.Add(time.Duration(i) * time.Minute),
			Note:               fmt.Sprintf("Offline batch item %d", i),
			CreatedAt:          batchTime,
			UpdatedAt:          batchTime,
		}
	}

	batchResp := doSync(t, env, token, syncengine.SyncRequest{
		LastSyncedAt: &fullPull.ServerTime,
		Push: syncengine.SyncPayload{
			Transactions: batchTxs,
		},
	})
	if batchResp.Stats.PushedAccepted != 200 {
		t.Fatalf("expected 200 batch transactions accepted, got %+v", batchResp.Stats)
	}
}
