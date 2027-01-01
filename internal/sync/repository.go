package syncengine

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// ProcessSync applies client pushes using record-level Last-Write-Wins (LWW)
// and pulls all server changes for the authenticated user since last_synced_at.
func (r *Repository) ProcessSync(ctx context.Context, userID uuid.UUID, req SyncRequest) (*SyncResponse, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin sync tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Capture serverTime from PostgreSQL clock inside the transaction so pull cursors
	// are completely immune to client clock skew.
	var serverTime time.Time
	if err := tx.QueryRow(ctx, `SELECT NOW()`).Scan(&serverTime); err != nil {
		return nil, fmt.Errorf("fetch server time: %w", err)
	}

	var stats SyncStats

	acc, ign, err := pushAccounts(ctx, tx, userID, serverTime, req.Push.Accounts)
	if err != nil {
		return nil, err
	}
	stats.PushedAccepted += acc
	stats.PushedIgnored += ign

	acc, ign, err = pushExchangeRates(ctx, tx, userID, serverTime, req.Push.ExchangeRates)
	if err != nil {
		return nil, err
	}
	stats.PushedAccepted += acc
	stats.PushedIgnored += ign

	acc, ign, err = pushCategories(ctx, tx, userID, serverTime, req.Push.Categories)
	if err != nil {
		return nil, err
	}
	stats.PushedAccepted += acc
	stats.PushedIgnored += ign

	acc, ign, err = pushAnnualPlans(ctx, tx, userID, serverTime, req.Push.AnnualPlans)
	if err != nil {
		return nil, err
	}
	stats.PushedAccepted += acc
	stats.PushedIgnored += ign

	acc, ign, err = pushTransactions(ctx, tx, userID, serverTime, req.Push.Transactions)
	if err != nil {
		return nil, err
	}
	stats.PushedAccepted += acc
	stats.PushedIgnored += ign

	acc, ign, err = pushDebtProfiles(ctx, tx, userID, serverTime, req.Push.DebtProfiles)
	if err != nil {
		return nil, err
	}
	stats.PushedAccepted += acc
	stats.PushedIgnored += ign

	acc, ign, err = pushRecurringTemplates(ctx, tx, userID, serverTime, req.Push.RecurringTemplates)
	if err != nil {
		return nil, err
	}
	stats.PushedAccepted += acc
	stats.PushedIgnored += ign

	acc, ign, err = pushReconciliationCheckpoints(ctx, tx, userID, serverTime, req.Push.ReconciliationCheckpoints)
	if err != nil {
		return nil, err
	}
	stats.PushedAccepted += acc
	stats.PushedIgnored += ign

	acc, ign, err = pushMonthlyClosings(ctx, tx, userID, serverTime, req.Push.MonthlyClosings)
	if err != nil {
		return nil, err
	}
	stats.PushedAccepted += acc
	stats.PushedIgnored += ign

	pull := newEmptyPayload()

	if pull.Accounts, err = pullAccounts(ctx, tx, userID, req.LastSyncedAt); err != nil {
		return nil, err
	}
	if pull.ExchangeRates, err = pullExchangeRates(ctx, tx, userID, req.LastSyncedAt); err != nil {
		return nil, err
	}
	if pull.Categories, err = pullCategories(ctx, tx, userID, req.LastSyncedAt); err != nil {
		return nil, err
	}
	if pull.AnnualPlans, err = pullAnnualPlans(ctx, tx, userID, req.LastSyncedAt); err != nil {
		return nil, err
	}
	if pull.Transactions, err = pullTransactions(ctx, tx, userID, req.LastSyncedAt); err != nil {
		return nil, err
	}
	if pull.DebtProfiles, err = pullDebtProfiles(ctx, tx, userID, req.LastSyncedAt); err != nil {
		return nil, err
	}
	if pull.RecurringTemplates, err = pullRecurringTemplates(ctx, tx, userID, req.LastSyncedAt); err != nil {
		return nil, err
	}
	if pull.ReconciliationCheckpoints, err = pullReconciliationCheckpoints(ctx, tx, userID, req.LastSyncedAt); err != nil {
		return nil, err
	}
	if pull.MonthlyClosings, err = pullMonthlyClosings(ctx, tx, userID, req.LastSyncedAt); err != nil {
		return nil, err
	}

	stats.PulledTotal = len(pull.Accounts) +
		len(pull.ExchangeRates) +
		len(pull.Categories) +
		len(pull.AnnualPlans) +
		len(pull.Transactions) +
		len(pull.DebtProfiles) +
		len(pull.RecurringTemplates) +
		len(pull.ReconciliationCheckpoints) +
		len(pull.MonthlyClosings)

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit sync tx: %w", err)
	}

	return &SyncResponse{
		ServerTime: serverTime.UTC(),
		Pull:       pull,
		Stats:      stats,
	}, nil
}

func pushAccounts(ctx context.Context, tx pgx.Tx, userID uuid.UUID, serverTime time.Time, items []Account) (int, int, error) {
	accepted, ignored := 0, 0
	for _, it := range items {
		tag, err := tx.Exec(ctx, `
			INSERT INTO accounts (
				id, user_id, name, type, currency_unit, precision, initial_balance, is_archived,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7::numeric(24,8), $8, $9, $10, $11, $12)
			ON CONFLICT (id) DO UPDATE SET
				name = EXCLUDED.name,
				type = EXCLUDED.type,
				currency_unit = EXCLUDED.currency_unit,
				precision = EXCLUDED.precision,
				initial_balance = EXCLUDED.initial_balance,
				is_archived = EXCLUDED.is_archived,
				updated_at = EXCLUDED.updated_at,
				deleted_at = EXCLUDED.deleted_at,
				server_updated_at = EXCLUDED.server_updated_at
			WHERE accounts.user_id = EXCLUDED.user_id
			  AND EXCLUDED.updated_at >= accounts.updated_at
		`, it.ID, userID, it.Name, it.Type, it.CurrencyUnit, it.Precision, defaultNumeric(it.InitialBalance, "0"),
			it.IsArchived, defaultTime(it.CreatedAt, serverTime), defaultTime(it.UpdatedAt, serverTime), it.DeletedAt, serverTime)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert account %s: %w", it.ID, err)
		}
		if tag.RowsAffected() > 0 {
			accepted++
		} else {
			ignored++
		}
	}
	return accepted, ignored, nil
}

func pushExchangeRates(ctx context.Context, tx pgx.Tx, userID uuid.UUID, serverTime time.Time, items []ExchangeRate) (int, int, error) {
	accepted, ignored := 0, 0
	for _, it := range items {
		tag, err := tx.Exec(ctx, `
			INSERT INTO exchange_rates (
				id, user_id, from_unit, to_unit, rate, effective_date,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES ($1, $2, $3, $4, $5::numeric(24,8), $6, $7, $8, $9, $10)
			ON CONFLICT (id) DO UPDATE SET
				from_unit = EXCLUDED.from_unit,
				to_unit = EXCLUDED.to_unit,
				rate = EXCLUDED.rate,
				effective_date = EXCLUDED.effective_date,
				updated_at = EXCLUDED.updated_at,
				deleted_at = EXCLUDED.deleted_at,
				server_updated_at = EXCLUDED.server_updated_at
			WHERE exchange_rates.user_id = EXCLUDED.user_id
			  AND EXCLUDED.updated_at >= exchange_rates.updated_at
		`, it.ID, userID, it.FromUnit, it.ToUnit, defaultNumeric(it.Rate, "1"), defaultTime(it.EffectiveDate, serverTime),
			defaultTime(it.CreatedAt, serverTime), defaultTime(it.UpdatedAt, serverTime), it.DeletedAt, serverTime)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert exchange_rate %s: %w", it.ID, err)
		}
		if tag.RowsAffected() > 0 {
			accepted++
		} else {
			ignored++
		}
	}
	return accepted, ignored, nil
}

func pushCategories(ctx context.Context, tx pgx.Tx, userID uuid.UUID, serverTime time.Time, items []Category) (int, int, error) {
	accepted, ignored := 0, 0
	for _, it := range items {
		tag, err := tx.Exec(ctx, `
			INSERT INTO categories (
				id, user_id, parent_id, name, type, sort_order, is_archived, system_key,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (id) DO UPDATE SET
				parent_id = EXCLUDED.parent_id,
				name = EXCLUDED.name,
				type = EXCLUDED.type,
				sort_order = EXCLUDED.sort_order,
				is_archived = EXCLUDED.is_archived,
				system_key = COALESCE(EXCLUDED.system_key, categories.system_key),
				updated_at = EXCLUDED.updated_at,
				deleted_at = EXCLUDED.deleted_at,
				server_updated_at = EXCLUDED.server_updated_at
			WHERE categories.user_id = EXCLUDED.user_id
			  AND EXCLUDED.updated_at >= categories.updated_at
		`, it.ID, userID, it.ParentID, it.Name, it.Type, it.SortOrder, it.IsArchived, it.SystemKey,
			defaultTime(it.CreatedAt, serverTime), defaultTime(it.UpdatedAt, serverTime), it.DeletedAt, serverTime)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert category %s: %w", it.ID, err)
		}
		if tag.RowsAffected() > 0 {
			accepted++
		} else {
			ignored++
		}
	}
	return accepted, ignored, nil
}

func pushAnnualPlans(ctx context.Context, tx pgx.Tx, userID uuid.UUID, serverTime time.Time, items []AnnualPlan) (int, int, error) {
	accepted, ignored := 0, 0
	for _, it := range items {
		tag, err := tx.Exec(ctx, `
			INSERT INTO annual_plans (
				id, user_id, category_id, year, month, planned_amount, is_override, flow_direction,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES ($1, $2, $3, $4, $5, $6::numeric(24,8), $7, $8, $9, $10, $11, $12)
			ON CONFLICT (id) DO UPDATE SET
				category_id = EXCLUDED.category_id,
				year = EXCLUDED.year,
				month = EXCLUDED.month,
				planned_amount = EXCLUDED.planned_amount,
				is_override = EXCLUDED.is_override,
				flow_direction = EXCLUDED.flow_direction,
				updated_at = EXCLUDED.updated_at,
				deleted_at = EXCLUDED.deleted_at,
				server_updated_at = EXCLUDED.server_updated_at
			WHERE annual_plans.user_id = EXCLUDED.user_id
			  AND EXCLUDED.updated_at >= annual_plans.updated_at
		`, it.ID, userID, it.CategoryID, it.Year, it.Month, defaultNumeric(it.PlannedAmount, "0"), it.IsOverride,
			defaultPlanFlowDirection(it.FlowDirection),
			defaultTime(it.CreatedAt, serverTime), defaultTime(it.UpdatedAt, serverTime), it.DeletedAt, serverTime)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert annual_plan %s: %w", it.ID, err)
		}
		if tag.RowsAffected() > 0 {
			accepted++
		} else {
			ignored++
		}
	}
	return accepted, ignored, nil
}

func pushTransactions(ctx context.Context, tx pgx.Tx, userID uuid.UUID, serverTime time.Time, items []Transaction) (int, int, error) {
	accepted, ignored := 0, 0
	for _, it := range items {
		tag, err := tx.Exec(ctx, `
			INSERT INTO transactions (
				id, user_id, type, account_id, to_account_id, category_id,
				amount, to_amount, frozen_exchange_rate, implicit_rate,
				transaction_date, note, recurring_template_id,
				debt_profile_id, debt_payment_group_id, debt_component,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES (
				$1, $2, $3, $4, $5, $6,
				$7::numeric(24,8), $8::numeric(24,8), $9::numeric(24,8), $10::numeric(24,8),
				$11, $12, $13,
				$14, $15, $16,
				$17, $18, $19, $20
			)
			ON CONFLICT (id) DO UPDATE SET
				type = EXCLUDED.type,
				account_id = EXCLUDED.account_id,
				to_account_id = EXCLUDED.to_account_id,
				category_id = EXCLUDED.category_id,
				amount = EXCLUDED.amount,
				to_amount = EXCLUDED.to_amount,
				frozen_exchange_rate = EXCLUDED.frozen_exchange_rate,
				implicit_rate = EXCLUDED.implicit_rate,
				transaction_date = EXCLUDED.transaction_date,
				note = EXCLUDED.note,
				recurring_template_id = EXCLUDED.recurring_template_id,
				debt_profile_id = EXCLUDED.debt_profile_id,
				debt_payment_group_id = EXCLUDED.debt_payment_group_id,
				debt_component = EXCLUDED.debt_component,
				updated_at = EXCLUDED.updated_at,
				deleted_at = EXCLUDED.deleted_at,
				server_updated_at = EXCLUDED.server_updated_at
			WHERE transactions.user_id = EXCLUDED.user_id
			  AND EXCLUDED.updated_at >= transactions.updated_at
		`, it.ID, userID, it.Type, it.AccountID, it.ToAccountID, it.CategoryID,
			defaultNumeric(it.Amount, "0"), it.ToAmount, defaultNumeric(it.FrozenExchangeRate, "1"), it.ImplicitRate,
			defaultTime(it.TransactionDate, serverTime), it.Note, it.RecurringTemplateID,
			it.DebtProfileID, it.DebtPaymentGroupID, it.DebtComponent,
			defaultTime(it.CreatedAt, serverTime), defaultTime(it.UpdatedAt, serverTime), it.DeletedAt, serverTime)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert transaction %s: %w", it.ID, err)
		}
		if tag.RowsAffected() > 0 {
			accepted++
		} else {
			ignored++
		}
	}
	return accepted, ignored, nil
}

func pushDebtProfiles(ctx context.Context, tx pgx.Tx, userID uuid.UUID, serverTime time.Time, items []DebtProfile) (int, int, error) {
	accepted, ignored := 0, 0
	for _, it := range items {
		tag, err := tx.Exec(ctx, `
			INSERT INTO debt_profiles (
				id, user_id, account_id, name, status,
				principal_amount, annual_interest_rate, term_months, schedule_type,
				insurance_mode, insurance_value, prepayment_mode,
				disbursement_date, first_payment_date, disbursement_account_id,
				principal_category_id, interest_category_id, insurance_category_id,
				link_goal_on_payment, auto_sync_plan, settled_at, note,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES (
				$1, $2, $3, $4, $5,
				$6::numeric(24,8), $7::numeric(12,6), $8, $9,
				$10, $11::numeric(24,8), $12,
				$13, $14, $15,
				$16, $17, $18,
				$19, $20, $21, $22,
				$23, $24, $25, $26
			)
			ON CONFLICT (id) DO UPDATE SET
				account_id = EXCLUDED.account_id,
				name = EXCLUDED.name,
				status = EXCLUDED.status,
				principal_amount = EXCLUDED.principal_amount,
				annual_interest_rate = EXCLUDED.annual_interest_rate,
				term_months = EXCLUDED.term_months,
				schedule_type = EXCLUDED.schedule_type,
				insurance_mode = EXCLUDED.insurance_mode,
				insurance_value = EXCLUDED.insurance_value,
				prepayment_mode = EXCLUDED.prepayment_mode,
				disbursement_date = EXCLUDED.disbursement_date,
				first_payment_date = EXCLUDED.first_payment_date,
				disbursement_account_id = EXCLUDED.disbursement_account_id,
				principal_category_id = EXCLUDED.principal_category_id,
				interest_category_id = EXCLUDED.interest_category_id,
				insurance_category_id = EXCLUDED.insurance_category_id,
				link_goal_on_payment = EXCLUDED.link_goal_on_payment,
				auto_sync_plan = EXCLUDED.auto_sync_plan,
				settled_at = EXCLUDED.settled_at,
				note = EXCLUDED.note,
				updated_at = EXCLUDED.updated_at,
				deleted_at = EXCLUDED.deleted_at,
				server_updated_at = EXCLUDED.server_updated_at
			WHERE debt_profiles.user_id = EXCLUDED.user_id
			  AND EXCLUDED.updated_at >= debt_profiles.updated_at
		`, it.ID, userID, it.AccountID, it.Name, it.Status,
			defaultNumeric(it.PrincipalAmount, "0"), defaultNumeric(it.AnnualInterestRate, "0"), it.TermMonths, it.ScheduleType,
			defaultNumeric(it.InsuranceMode, "none"), defaultNumeric(it.InsuranceValue, "0"), defaultNumeric(it.PrepaymentMode, "reduce_installment"),
			defaultTime(it.DisbursementDate, serverTime), defaultTime(it.FirstPaymentDate, serverTime), it.DisbursementAccountID,
			it.PrincipalCategoryID, it.InterestCategoryID, it.InsuranceCategoryID,
			it.LinkGoalOnPayment, it.AutoSyncPlan, it.SettledAt, it.Note,
			defaultTime(it.CreatedAt, serverTime), defaultTime(it.UpdatedAt, serverTime), it.DeletedAt, serverTime)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert debt_profile %s: %w", it.ID, err)
		}
		if tag.RowsAffected() > 0 {
			accepted++
		} else {
			ignored++
		}
	}
	return accepted, ignored, nil
}

func pushRecurringTemplates(ctx context.Context, tx pgx.Tx, userID uuid.UUID, serverTime time.Time, items []RecurringTemplate) (int, int, error) {
	accepted, ignored := 0, 0
	for _, it := range items {
		tag, err := tx.Exec(ctx, `
			INSERT INTO recurring_templates (
				id, user_id, name, type, account_id, to_account_id, category_id,
				default_amount, day_of_month, note, is_active,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES (
				$1, $2, $3, $4, $5, $6, $7,
				$8::numeric(24,8), $9, $10, $11,
				$12, $13, $14, $15
			)
			ON CONFLICT (id) DO UPDATE SET
				name = EXCLUDED.name,
				type = EXCLUDED.type,
				account_id = EXCLUDED.account_id,
				to_account_id = EXCLUDED.to_account_id,
				category_id = EXCLUDED.category_id,
				default_amount = EXCLUDED.default_amount,
				day_of_month = EXCLUDED.day_of_month,
				note = EXCLUDED.note,
				is_active = EXCLUDED.is_active,
				updated_at = EXCLUDED.updated_at,
				deleted_at = EXCLUDED.deleted_at,
				server_updated_at = EXCLUDED.server_updated_at
			WHERE recurring_templates.user_id = EXCLUDED.user_id
			  AND EXCLUDED.updated_at >= recurring_templates.updated_at
		`, it.ID, userID, it.Name, it.Type, it.AccountID, it.ToAccountID, it.CategoryID,
			defaultNumeric(it.DefaultAmount, "0"), it.DayOfMonth, it.Note, it.IsActive,
			defaultTime(it.CreatedAt, serverTime), defaultTime(it.UpdatedAt, serverTime), it.DeletedAt, serverTime)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert recurring_template %s: %w", it.ID, err)
		}
		if tag.RowsAffected() > 0 {
			accepted++
		} else {
			ignored++
		}
	}
	return accepted, ignored, nil
}

func pushReconciliationCheckpoints(ctx context.Context, tx pgx.Tx, userID uuid.UUID, serverTime time.Time, items []ReconciliationCheckpoint) (int, int, error) {
	accepted, ignored := 0, 0
	for _, it := range items {
		tag, err := tx.Exec(ctx, `
			INSERT INTO reconciliation_checkpoints (
				id, user_id, account_id, reconciled_at, system_balance, actual_balance, difference,
				adjustment_transaction_id, note, created_at, updated_at, deleted_at, server_updated_at
			) VALUES (
				$1, $2, $3, $4, $5::numeric(24,8), $6::numeric(24,8), $7::numeric(24,8),
				$8, $9, $10, $11, $12, $13
			)
			ON CONFLICT (id) DO UPDATE SET
				account_id = EXCLUDED.account_id,
				reconciled_at = EXCLUDED.reconciled_at,
				system_balance = EXCLUDED.system_balance,
				actual_balance = EXCLUDED.actual_balance,
				difference = EXCLUDED.difference,
				adjustment_transaction_id = EXCLUDED.adjustment_transaction_id,
				note = EXCLUDED.note,
				updated_at = EXCLUDED.updated_at,
				deleted_at = EXCLUDED.deleted_at,
				server_updated_at = EXCLUDED.server_updated_at
			WHERE reconciliation_checkpoints.user_id = EXCLUDED.user_id
			  AND EXCLUDED.updated_at >= reconciliation_checkpoints.updated_at
		`, it.ID, userID, it.AccountID, defaultTime(it.ReconciledAt, serverTime),
			defaultNumeric(it.SystemBalance, "0"), defaultNumeric(it.ActualBalance, "0"), defaultNumeric(it.Difference, "0"),
			it.AdjustmentTransactionID, it.Note,
			defaultTime(it.CreatedAt, serverTime), defaultTime(it.UpdatedAt, serverTime), it.DeletedAt, serverTime)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert reconciliation_checkpoint %s: %w", it.ID, err)
		}
		if tag.RowsAffected() > 0 {
			accepted++
		} else {
			ignored++
		}
	}
	return accepted, ignored, nil
}

func pullAccounts(ctx context.Context, tx pgx.Tx, userID uuid.UUID, since *time.Time) ([]Account, error) {
	rows, err := querySince(ctx, tx, `
		SELECT id, user_id, name, type, currency_unit, precision, initial_balance::text, is_archived,
		       created_at, updated_at, deleted_at, server_updated_at
		FROM accounts`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("pull accounts: %w", err)
	}
	defer rows.Close()

	out := []Account{}
	for rows.Next() {
		var it Account
		if err := rows.Scan(&it.ID, &it.UserID, &it.Name, &it.Type, &it.CurrencyUnit, &it.Precision,
			&it.InitialBalance, &it.IsArchived, &it.CreatedAt, &it.UpdatedAt, &it.DeletedAt, &it.ServerUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan account: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func pullExchangeRates(ctx context.Context, tx pgx.Tx, userID uuid.UUID, since *time.Time) ([]ExchangeRate, error) {
	rows, err := querySince(ctx, tx, `
		SELECT id, user_id, from_unit, to_unit, rate::text, effective_date,
		       created_at, updated_at, deleted_at, server_updated_at
		FROM exchange_rates`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("pull exchange_rates: %w", err)
	}
	defer rows.Close()

	out := []ExchangeRate{}
	for rows.Next() {
		var it ExchangeRate
		if err := rows.Scan(&it.ID, &it.UserID, &it.FromUnit, &it.ToUnit, &it.Rate, &it.EffectiveDate,
			&it.CreatedAt, &it.UpdatedAt, &it.DeletedAt, &it.ServerUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan exchange_rate: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func pullCategories(ctx context.Context, tx pgx.Tx, userID uuid.UUID, since *time.Time) ([]Category, error) {
	rows, err := querySince(ctx, tx, `
		SELECT id, user_id, parent_id, name, type, sort_order, is_archived, system_key,
		       created_at, updated_at, deleted_at, server_updated_at
		FROM categories`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("pull categories: %w", err)
	}
	defer rows.Close()

	out := []Category{}
	for rows.Next() {
		var it Category
		if err := rows.Scan(&it.ID, &it.UserID, &it.ParentID, &it.Name, &it.Type, &it.SortOrder, &it.IsArchived, &it.SystemKey,
			&it.CreatedAt, &it.UpdatedAt, &it.DeletedAt, &it.ServerUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan category: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func pullAnnualPlans(ctx context.Context, tx pgx.Tx, userID uuid.UUID, since *time.Time) ([]AnnualPlan, error) {
	rows, err := querySince(ctx, tx, `
		SELECT id, user_id, category_id, year, month, planned_amount::text, is_override, flow_direction,
		       created_at, updated_at, deleted_at, server_updated_at
		FROM annual_plans`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("pull annual_plans: %w", err)
	}
	defer rows.Close()

	out := []AnnualPlan{}
	for rows.Next() {
		var it AnnualPlan
		if err := rows.Scan(&it.ID, &it.UserID, &it.CategoryID, &it.Year, &it.Month, &it.PlannedAmount, &it.IsOverride, &it.FlowDirection,
			&it.CreatedAt, &it.UpdatedAt, &it.DeletedAt, &it.ServerUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan annual_plan: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func pullTransactions(ctx context.Context, tx pgx.Tx, userID uuid.UUID, since *time.Time) ([]Transaction, error) {
	rows, err := querySince(ctx, tx, `
		SELECT id, user_id, type, account_id, to_account_id, category_id,
		       amount::text, to_amount::text, frozen_exchange_rate::text, implicit_rate::text,
		       transaction_date, note, recurring_template_id,
		       debt_profile_id, debt_payment_group_id, debt_component,
		       created_at, updated_at, deleted_at, server_updated_at
		FROM transactions`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("pull transactions: %w", err)
	}
	defer rows.Close()

	out := []Transaction{}
	for rows.Next() {
		var it Transaction
		if err := rows.Scan(&it.ID, &it.UserID, &it.Type, &it.AccountID, &it.ToAccountID, &it.CategoryID,
			&it.Amount, &it.ToAmount, &it.FrozenExchangeRate, &it.ImplicitRate,
			&it.TransactionDate, &it.Note, &it.RecurringTemplateID,
			&it.DebtProfileID, &it.DebtPaymentGroupID, &it.DebtComponent,
			&it.CreatedAt, &it.UpdatedAt, &it.DeletedAt, &it.ServerUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan transaction: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func pullDebtProfiles(ctx context.Context, tx pgx.Tx, userID uuid.UUID, since *time.Time) ([]DebtProfile, error) {
	rows, err := querySince(ctx, tx, `
		SELECT id, user_id, account_id, name, status,
		       principal_amount::text, annual_interest_rate::text, term_months, schedule_type,
		       insurance_mode, insurance_value::text, prepayment_mode,
		       disbursement_date, first_payment_date, disbursement_account_id,
		       principal_category_id, interest_category_id, insurance_category_id,
		       link_goal_on_payment, auto_sync_plan, settled_at, note,
		       created_at, updated_at, deleted_at, server_updated_at
		FROM debt_profiles`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("pull debt_profiles: %w", err)
	}
	defer rows.Close()

	out := []DebtProfile{}
	for rows.Next() {
		var it DebtProfile
		if err := rows.Scan(
			&it.ID, &it.UserID, &it.AccountID, &it.Name, &it.Status,
			&it.PrincipalAmount, &it.AnnualInterestRate, &it.TermMonths, &it.ScheduleType,
			&it.InsuranceMode, &it.InsuranceValue, &it.PrepaymentMode,
			&it.DisbursementDate, &it.FirstPaymentDate, &it.DisbursementAccountID,
			&it.PrincipalCategoryID, &it.InterestCategoryID, &it.InsuranceCategoryID,
			&it.LinkGoalOnPayment, &it.AutoSyncPlan, &it.SettledAt, &it.Note,
			&it.CreatedAt, &it.UpdatedAt, &it.DeletedAt, &it.ServerUpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan debt_profile: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func pullRecurringTemplates(ctx context.Context, tx pgx.Tx, userID uuid.UUID, since *time.Time) ([]RecurringTemplate, error) {
	rows, err := querySince(ctx, tx, `
		SELECT id, user_id, name, type, account_id, to_account_id, category_id,
		       default_amount::text, day_of_month, note, is_active,
		       created_at, updated_at, deleted_at, server_updated_at
		FROM recurring_templates`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("pull recurring_templates: %w", err)
	}
	defer rows.Close()

	out := []RecurringTemplate{}
	for rows.Next() {
		var it RecurringTemplate
		if err := rows.Scan(&it.ID, &it.UserID, &it.Name, &it.Type, &it.AccountID, &it.ToAccountID, &it.CategoryID,
			&it.DefaultAmount, &it.DayOfMonth, &it.Note, &it.IsActive,
			&it.CreatedAt, &it.UpdatedAt, &it.DeletedAt, &it.ServerUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan recurring_template: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func pullReconciliationCheckpoints(ctx context.Context, tx pgx.Tx, userID uuid.UUID, since *time.Time) ([]ReconciliationCheckpoint, error) {
	rows, err := querySince(ctx, tx, `
		SELECT id, user_id, account_id, reconciled_at, system_balance::text, actual_balance::text, difference::text,
		       adjustment_transaction_id, note, created_at, updated_at, deleted_at, server_updated_at
		FROM reconciliation_checkpoints`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("pull reconciliation_checkpoints: %w", err)
	}
	defer rows.Close()

	out := []ReconciliationCheckpoint{}
	for rows.Next() {
		var it ReconciliationCheckpoint
		if err := rows.Scan(&it.ID, &it.UserID, &it.AccountID, &it.ReconciledAt, &it.SystemBalance, &it.ActualBalance,
			&it.Difference, &it.AdjustmentTransactionID, &it.Note,
			&it.CreatedAt, &it.UpdatedAt, &it.DeletedAt, &it.ServerUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan reconciliation_checkpoint: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func pushMonthlyClosings(ctx context.Context, tx pgx.Tx, userID uuid.UUID, serverTime time.Time, items []MonthlyClosing) (int, int, error) {
	accepted, ignored := 0, 0
	for _, it := range items {
		itemsJSON := it.ItemsJSON
		if len(itemsJSON) == 0 {
			itemsJSON = []byte("[]")
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO monthly_closings (
				id, user_id, year, month, base_currency,
				schema_version, opening_savings, income_actual, expense_actual,
				debt_inflow_actual, debt_outflow_actual, investment_inflow_actual, investment_outflow_actual,
				adjustments_actual, closing_savings, reconciled_at_close,
				total_saved_from_budget, total_rolled_over, total_drawn_from_savings, net_result,
				items_json, savings_transaction_id, note, closed_at,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES (
				$1, $2, $3, $4, $5,
				$6, $7::numeric(24,8), $8::numeric(24,8), $9::numeric(24,8),
				$10::numeric(24,8), $11::numeric(24,8), $12::numeric(24,8), $13::numeric(24,8),
				$14::numeric(24,8), $15::numeric(24,8), $16,
				$17::numeric(24,8), $18::numeric(24,8), $19::numeric(24,8), $20::numeric(24,8),
				$21::jsonb, $22, $23, $24,
				$25, $26, $27, $28
			)
			ON CONFLICT (id) DO UPDATE SET
				year = EXCLUDED.year,
				month = EXCLUDED.month,
				base_currency = EXCLUDED.base_currency,
				schema_version = EXCLUDED.schema_version,
				opening_savings = EXCLUDED.opening_savings,
				income_actual = EXCLUDED.income_actual,
				expense_actual = EXCLUDED.expense_actual,
				debt_inflow_actual = EXCLUDED.debt_inflow_actual,
				debt_outflow_actual = EXCLUDED.debt_outflow_actual,
				investment_inflow_actual = EXCLUDED.investment_inflow_actual,
				investment_outflow_actual = EXCLUDED.investment_outflow_actual,
				adjustments_actual = EXCLUDED.adjustments_actual,
				closing_savings = EXCLUDED.closing_savings,
				reconciled_at_close = EXCLUDED.reconciled_at_close,
				total_saved_from_budget = EXCLUDED.total_saved_from_budget,
				total_rolled_over = EXCLUDED.total_rolled_over,
				total_drawn_from_savings = EXCLUDED.total_drawn_from_savings,
				net_result = EXCLUDED.net_result,
				items_json = EXCLUDED.items_json,
				savings_transaction_id = EXCLUDED.savings_transaction_id,
				note = EXCLUDED.note,
				closed_at = EXCLUDED.closed_at,
				updated_at = EXCLUDED.updated_at,
				deleted_at = EXCLUDED.deleted_at,
				server_updated_at = EXCLUDED.server_updated_at
			WHERE monthly_closings.user_id = EXCLUDED.user_id
			  AND EXCLUDED.updated_at >= monthly_closings.updated_at
		`, it.ID, userID, it.Year, it.Month, defaultNumeric(it.BaseCurrency, "USD"),
			defaultSchemaVersion(it.SchemaVersion),
			defaultNumeric(it.OpeningSavings, "0"),
			defaultNumeric(it.IncomeActual, "0"),
			defaultNumeric(it.ExpenseActual, "0"),
			defaultNumeric(it.DebtInflowActual, "0"),
			defaultNumeric(it.DebtOutflowActual, "0"),
			defaultNumeric(it.InvestmentInflowActual, "0"),
			defaultNumeric(it.InvestmentOutflowActual, "0"),
			defaultNumeric(it.AdjustmentsActual, "0"),
			defaultNumeric(it.ClosingSavings, "0"),
			it.ReconciledAtClose,
			defaultNumeric(it.TotalSavedFromBudget, "0"),
			defaultNumeric(it.TotalRolledOver, "0"),
			defaultNumeric(it.TotalDrawnFromSavings, "0"),
			defaultNumeric(it.NetResult, "0"),
			string(itemsJSON), it.SavingsTransactionID, it.Note, defaultTime(it.ClosedAt, serverTime),
			defaultTime(it.CreatedAt, serverTime), defaultTime(it.UpdatedAt, serverTime), it.DeletedAt, serverTime)
		if err != nil {
			return 0, 0, fmt.Errorf("upsert monthly_closing %s: %w", it.ID, err)
		}
		if tag.RowsAffected() > 0 {
			accepted++
		} else {
			ignored++
		}
	}
	return accepted, ignored, nil
}

func pullMonthlyClosings(ctx context.Context, tx pgx.Tx, userID uuid.UUID, since *time.Time) ([]MonthlyClosing, error) {
	rows, err := querySince(ctx, tx, `
		SELECT id, user_id, year, month, base_currency,
		       schema_version, opening_savings::text, income_actual::text, expense_actual::text,
		       debt_inflow_actual::text, debt_outflow_actual::text, investment_inflow_actual::text, investment_outflow_actual::text,
		       adjustments_actual::text, closing_savings::text, reconciled_at_close,
		       total_saved_from_budget::text, total_rolled_over::text, total_drawn_from_savings::text, net_result::text,
		       items_json, savings_transaction_id, note, closed_at,
		       created_at, updated_at, deleted_at, server_updated_at
		FROM monthly_closings`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("pull monthly_closings: %w", err)
	}
	defer rows.Close()

	out := []MonthlyClosing{}
	for rows.Next() {
		var it MonthlyClosing
		if err := rows.Scan(
			&it.ID, &it.UserID, &it.Year, &it.Month, &it.BaseCurrency,
			&it.SchemaVersion, &it.OpeningSavings, &it.IncomeActual, &it.ExpenseActual,
			&it.DebtInflowActual, &it.DebtOutflowActual, &it.InvestmentInflowActual, &it.InvestmentOutflowActual,
			&it.AdjustmentsActual, &it.ClosingSavings, &it.ReconciledAtClose,
			&it.TotalSavedFromBudget, &it.TotalRolledOver, &it.TotalDrawnFromSavings, &it.NetResult,
			&it.ItemsJSON, &it.SavingsTransactionID, &it.Note, &it.ClosedAt,
			&it.CreatedAt, &it.UpdatedAt, &it.DeletedAt, &it.ServerUpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan monthly_closing: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func querySince(ctx context.Context, tx pgx.Tx, baseQuery string, userID uuid.UUID, since *time.Time) (pgx.Rows, error) {
	if since == nil {
		return tx.Query(ctx, baseQuery+` WHERE user_id = $1 ORDER BY server_updated_at ASC`, userID)
	}
	return tx.Query(ctx, baseQuery+` WHERE user_id = $1 AND server_updated_at > $2 ORDER BY server_updated_at ASC`, userID, *since)
}

func defaultNumeric(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func defaultPlanFlowDirection(v string) string {
	switch v {
	case "inflow", "outflow", "default":
		return v
	default:
		return "default"
	}
}

func defaultSchemaVersion(v int16) int16 {
	if v <= 0 {
		return 2
	}
	return v
}

func defaultTime(t, fallback time.Time) time.Time {
	if t.IsZero() {
		return fallback
	}
	return t.UTC()
}
