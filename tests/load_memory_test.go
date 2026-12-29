package tests

import (
	"fmt"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	syncengine "github.com/adhes14/personal-finance-backend/internal/sync"
)

func TestSyncLoadAndMemoryBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping load/memory test in short mode")
	}

	env := setupTestEnv(t)
	defer env.cleanup()

	const (
		numUsers      = 15
		syncsPerUser  = 4
		txsPerSync    = 20
		maxHeapInuseB = 128 * 1024 * 1024 // 128 MB PRD budget
		maxSysB       = 192 * 1024 * 1024 // Comfortably within <= 256 MB total runtime budget
	)

	type userFixture struct {
		id        uuid.UUID
		token     string
		accountID uuid.UUID
	}

	users := make([]userFixture, numUsers)
	baseTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	for i := 0; i < numUsers; i++ {
		uid, token := registerTestUser(t, env, fmt.Sprintf("load-%d@example.com", i))
		accID := uuid.New()
		doSync(t, env, token, syncengine.SyncRequest{
			Push: syncengine.SyncPayload{
				Accounts: []syncengine.Account{{
					ID:             accID,
					UserID:         uid,
					Name:           "Load Bank",
					Type:           "bank",
					CurrencyUnit:   "USD",
					Precision:      2,
					InitialBalance: "5000.00",
					CreatedAt:      baseTime,
					UpdatedAt:      baseTime,
				}},
			},
		})
		users[i] = userFixture{id: uid, token: token, accountID: accID}
	}

	var (
		mu        sync.Mutex
		latencies = make([]time.Duration, 0, numUsers*syncsPerUser)
		wg        sync.WaitGroup
	)

	startAll := time.Now()
	for i := 0; i < numUsers; i++ {
		u := users[i]
		wg.Add(1)
		go func(worker int, uf userFixture) {
			defer wg.Done()
			var lastSynced *time.Time
			for s := 0; s < syncsPerUser; s++ {
				now := baseTime.Add(time.Duration(worker*100+s*10) * time.Minute)
				txs := make([]syncengine.Transaction, txsPerSync)
				for j := 0; j < txsPerSync; j++ {
					txs[j] = syncengine.Transaction{
						ID:                 uuid.New(),
						UserID:             uf.id,
						Type:               "expense",
						AccountID:          uf.accountID,
						Amount:             fmt.Sprintf("%d.50", (j%30)+1),
						FrozenExchangeRate: "1",
						TransactionDate:    now.Add(time.Duration(j) * time.Second),
						Note:               fmt.Sprintf("load w=%d s=%d j=%d", worker, s, j),
						CreatedAt:          now,
						UpdatedAt:          now,
					}
				}

				reqStart := time.Now()
				resp := doSync(t, env, uf.token, syncengine.SyncRequest{
					LastSyncedAt: lastSynced,
					Push: syncengine.SyncPayload{
						Transactions: txs,
					},
				})
				elapsed := time.Since(reqStart)
				lastSynced = &resp.ServerTime

				mu.Lock()
				latencies = append(latencies, elapsed)
				mu.Unlock()
			}
		}(i, u)
	}
	wg.Wait()
	totalElapsed := time.Since(startAll)

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[len(latencies)/2]
	p95 := latencies[(len(latencies)*95)/100]

	t.Logf(
		"Load summary: users=%d requests=%d total_txs=%d wall=%s p50=%s p95=%s HeapAlloc=%.2fMiB HeapInuse=%.2fMiB Sys=%.2fMiB",
		numUsers,
		len(latencies),
		numUsers*syncsPerUser*txsPerSync,
		totalElapsed.Round(time.Millisecond),
		p50.Round(time.Millisecond),
		p95.Round(time.Millisecond),
		float64(ms.HeapAlloc)/(1024*1024),
		float64(ms.HeapInuse)/(1024*1024),
		float64(ms.Sys)/(1024*1024),
	)

	if ms.HeapInuse > maxHeapInuseB {
		t.Fatalf("HeapInuse %.2f MiB exceeded 128 MiB PRD target", float64(ms.HeapInuse)/(1024*1024))
	}
	if ms.Sys > maxSysB {
		t.Fatalf("Sys %.2f MiB exceeded 192 MiB ceiling (PRD <= 256 MiB)", float64(ms.Sys)/(1024*1024))
	}
}

func BenchmarkSyncEndpoint(b *testing.B) {
	env := setupTestEnv(b)
	defer env.cleanup()

	uid, token := registerTestUser(b, env, "bench@example.com")
	accID := uuid.New()
	baseTime := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	initResp := doSync(b, env, token, syncengine.SyncRequest{
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{{
				ID:             accID,
				UserID:         uid,
				Name:           "Bench Bank",
				Type:           "bank",
				CurrencyUnit:   "USD",
				Precision:      2,
				InitialBalance: "1000.00",
				CreatedAt:      baseTime,
				UpdatedAt:      baseTime,
			}},
		},
	})
	lastSynced := &initResp.ServerTime

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		now := baseTime.Add(time.Duration(i+1) * time.Second)
		resp := doSync(b, env, token, syncengine.SyncRequest{
			LastSyncedAt: lastSynced,
			Push: syncengine.SyncPayload{
				Transactions: []syncengine.Transaction{{
					ID:                 uuid.New(),
					UserID:             uid,
					Type:               "expense",
					AccountID:          accID,
					Amount:             "12.34",
					FrozenExchangeRate: "1",
					TransactionDate:    now,
					Note:               "bench item",
					CreatedAt:          now,
					UpdatedAt:          now,
				}},
			},
		})
		lastSynced = &resp.ServerTime
	}
}
