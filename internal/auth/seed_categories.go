package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type defaultCategorySpec struct {
	Type          string
	Name          string
	Subcategories []string
}

var defaultCategoryTaxonomy = []defaultCategorySpec{
	// Income
	{Type: "income", Name: "Salary & Wages", Subcategories: []string{"Primary Salary", "Bonus & Overtime"}},
	{Type: "income", Name: "Freelance & Business"},
	{Type: "income", Name: "Investment Income", Subcategories: []string{"Dividends", "Interest"}},
	{Type: "income", Name: "Other Income"},

	// Expense
	{Type: "expense", Name: "Housing", Subcategories: []string{"Rent / Mortgage", "Utilities", "Internet & Phone", "Maintenance"}},
	{Type: "expense", Name: "Food & Dining", Subcategories: []string{"Groceries", "Restaurants & Cafes"}},
	{Type: "expense", Name: "Transportation", Subcategories: []string{"Fuel", "Public Transit", "Vehicle Maintenance"}},
	{Type: "expense", Name: "Health & Wellness", Subcategories: []string{"Medical & Pharmacy", "Gym & Sports"}},
	{Type: "expense", Name: "Personal & Lifestyle", Subcategories: []string{"Clothing", "Entertainment", "Subscriptions"}},
	{Type: "expense", Name: "Education"},
	{Type: "expense", Name: "Taxes & Fees"},
	{Type: "expense", Name: "Financing Costs", Subcategories: []string{"Loan Interest", "Debt Insurance"}},
	{Type: "expense", Name: "Other Expenses"},

	// Savings
	{Type: "savings", Name: "Emergency Fund"},
	{Type: "savings", Name: "Short-Term Goals", Subcategories: []string{"Travel", "Major Purchases"}},
	{Type: "savings", Name: "General Savings"},

	// Investment
	{Type: "investment", Name: "Stocks & ETFs"},
	{Type: "investment", Name: "Crypto Assets"},
	{Type: "investment", Name: "Fixed Income & Bonds"},
	{Type: "investment", Name: "Real Estate & Other"},

	// Debt
	{Type: "debt", Name: "Credit Cards"},
	{Type: "debt", Name: "Personal Loans"},
	{Type: "debt", Name: "Mortgage / Auto Loan"},
	{Type: "debt", Name: "Other Debt"},
}

// SeedDefaultCategories inserts the 2-level starter category catalog for a newly
// created user within the caller's transaction so every device pulls it on first sync.
func SeedDefaultCategories(ctx context.Context, tx pgx.Tx, userID uuid.UUID, now time.Time) error {
	return seedDefaultCategories(ctx, tx, userID, now)
}

func seedDefaultCategories(ctx context.Context, tx pgx.Tx, userID uuid.UUID, now time.Time) error {
	ts := now.UTC()
	parentOrder := make(map[string]int32)

	for _, spec := range defaultCategoryTaxonomy {
		parentOrder[spec.Type] += 10
		parentID := uuid.New()

		_, err := tx.Exec(ctx, `
			INSERT INTO categories (
				id, user_id, parent_id, name, type, sort_order, is_archived,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES ($1, $2, NULL, $3, $4, $5, FALSE, $6, $6, NULL, $6)
		`, parentID, userID, spec.Name, spec.Type, parentOrder[spec.Type], ts)
		if err != nil {
			return fmt.Errorf("seed parent category %q (%s): %w", spec.Name, spec.Type, err)
		}

		for i, subName := range spec.Subcategories {
			childID := uuid.New()
			childOrder := int32((i + 1) * 10)
			_, err := tx.Exec(ctx, `
				INSERT INTO categories (
					id, user_id, parent_id, name, type, sort_order, is_archived,
					created_at, updated_at, deleted_at, server_updated_at
				) VALUES ($1, $2, $3, $4, $5, $6, FALSE, $7, $7, NULL, $7)
			`, childID, userID, parentID, subName, spec.Type, childOrder, ts)
			if err != nil {
				return fmt.Errorf("seed subcategory %q under %q: %w", subName, spec.Name, err)
			}
		}
	}

	return nil
}
