package auth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	SystemKeyFinancingCosts = "financing_costs"
	SystemKeyLoanInterest   = "loan_interest"
	SystemKeyDebtInsurance  = "debt_insurance"
)

type defaultSubcategorySpec struct {
	Name      string
	SystemKey string
}

type defaultCategorySpec struct {
	Type          string
	Name          string
	SystemKey     string
	Subcategories []defaultSubcategorySpec
}

// NormalizeLocale maps any raw BCP 47 tag to a supported starter taxonomy locale ("en", "es-419", "it").
func NormalizeLocale(raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return "en"
	}
	primary := trimmed
	if idx := strings.IndexAny(trimmed, "-_"); idx >= 0 {
		primary = trimmed[:idx]
	}
	switch primary {
	case "es":
		return "es-419"
	case "it":
		return "it"
	default:
		return "en"
	}
}

var defaultCategoryTaxonomies = map[string][]defaultCategorySpec{
	"en": {
		// Income
		{Type: "income", Name: "Salary & Wages", Subcategories: []defaultSubcategorySpec{{Name: "Primary Salary"}, {Name: "Bonus & Overtime"}}},
		{Type: "income", Name: "Freelance & Business", Subcategories: []defaultSubcategorySpec{{Name: "Freelance & Business"}}},
		{Type: "income", Name: "Investment Income", Subcategories: []defaultSubcategorySpec{{Name: "Dividends"}, {Name: "Interest"}}},
		{Type: "income", Name: "Other Income", Subcategories: []defaultSubcategorySpec{{Name: "Other Income"}}},

		// Expense
		{Type: "expense", Name: "Housing", Subcategories: []defaultSubcategorySpec{{Name: "Rent / Mortgage"}, {Name: "Utilities"}, {Name: "Internet & Phone"}, {Name: "Maintenance"}}},
		{Type: "expense", Name: "Food & Dining", Subcategories: []defaultSubcategorySpec{{Name: "Groceries"}, {Name: "Restaurants & Cafes"}}},
		{Type: "expense", Name: "Transportation", Subcategories: []defaultSubcategorySpec{{Name: "Fuel"}, {Name: "Public Transit"}, {Name: "Vehicle Maintenance"}}},
		{Type: "expense", Name: "Health & Wellness", Subcategories: []defaultSubcategorySpec{{Name: "Medical & Pharmacy"}, {Name: "Gym & Sports"}}},
		{Type: "expense", Name: "Personal & Lifestyle", Subcategories: []defaultSubcategorySpec{{Name: "Clothing"}, {Name: "Entertainment"}, {Name: "Subscriptions"}}},
		{Type: "expense", Name: "Education", Subcategories: []defaultSubcategorySpec{{Name: "Education"}}},
		{Type: "expense", Name: "Taxes & Fees", Subcategories: []defaultSubcategorySpec{{Name: "Taxes & Fees"}}},
		{Type: "expense", Name: "Financing Costs", SystemKey: SystemKeyFinancingCosts, Subcategories: []defaultSubcategorySpec{
			{Name: "Loan Interest", SystemKey: SystemKeyLoanInterest},
			{Name: "Debt Insurance", SystemKey: SystemKeyDebtInsurance},
		}},
		{Type: "expense", Name: "Other Expenses", Subcategories: []defaultSubcategorySpec{{Name: "Other Expenses"}}},

		// Savings
		{Type: "savings", Name: "Emergency Fund", Subcategories: []defaultSubcategorySpec{{Name: "Emergency Fund"}}},
		{Type: "savings", Name: "Short-Term Goals", Subcategories: []defaultSubcategorySpec{{Name: "Travel"}, {Name: "Major Purchases"}}},
		{Type: "savings", Name: "General Savings", Subcategories: []defaultSubcategorySpec{{Name: "General Savings"}}},

		// Investment
		{Type: "investment", Name: "Stocks & ETFs", Subcategories: []defaultSubcategorySpec{{Name: "Stocks & ETFs"}}},
		{Type: "investment", Name: "Crypto Assets", Subcategories: []defaultSubcategorySpec{{Name: "Crypto Assets"}}},
		{Type: "investment", Name: "Fixed Income & Bonds", Subcategories: []defaultSubcategorySpec{{Name: "Fixed Income & Bonds"}}},
		{Type: "investment", Name: "Real Estate & Other", Subcategories: []defaultSubcategorySpec{{Name: "Real Estate & Other"}}},

		// Debt
		{Type: "debt", Name: "Credit Cards", Subcategories: []defaultSubcategorySpec{{Name: "Credit Cards"}}},
		{Type: "debt", Name: "Personal Loans", Subcategories: []defaultSubcategorySpec{{Name: "Personal Loans"}}},
		{Type: "debt", Name: "Mortgage / Auto Loan", Subcategories: []defaultSubcategorySpec{{Name: "Mortgage / Auto Loan"}}},
		{Type: "debt", Name: "Other Debt", Subcategories: []defaultSubcategorySpec{{Name: "Other Debt"}}},
	},
	"es-419": {
		// Income
		{Type: "income", Name: "Sueldo y salarios", Subcategories: []defaultSubcategorySpec{{Name: "Salario principal"}, {Name: "Bonos y horas extra"}}},
		{Type: "income", Name: "Freelance y negocios", Subcategories: []defaultSubcategorySpec{{Name: "Freelance y negocios"}}},
		{Type: "income", Name: "Ingresos por inversiones", Subcategories: []defaultSubcategorySpec{{Name: "Dividendos"}, {Name: "Intereses"}}},
		{Type: "income", Name: "Otros ingresos", Subcategories: []defaultSubcategorySpec{{Name: "Otros ingresos"}}},

		// Expense
		{Type: "expense", Name: "Vivienda", Subcategories: []defaultSubcategorySpec{{Name: "Alquiler / Hipoteca"}, {Name: "Servicios básicos"}, {Name: "Internet y telefonía"}, {Name: "Mantenimiento"}}},
		{Type: "expense", Name: "Alimentación", Subcategories: []defaultSubcategorySpec{{Name: "Supermercado"}, {Name: "Restaurantes y cafés"}}},
		{Type: "expense", Name: "Transporte", Subcategories: []defaultSubcategorySpec{{Name: "Combustible"}, {Name: "Transporte público"}, {Name: "Mantenimiento de vehículo"}}},
		{Type: "expense", Name: "Salud y bienestar", Subcategories: []defaultSubcategorySpec{{Name: "Médicos y farmacia"}, {Name: "Gimnasio y deportes"}}},
		{Type: "expense", Name: "Personal y estilo de vida", Subcategories: []defaultSubcategorySpec{{Name: "Ropa"}, {Name: "Entretenimiento"}, {Name: "Suscripciones"}}},
		{Type: "expense", Name: "Educación", Subcategories: []defaultSubcategorySpec{{Name: "Educación"}}},
		{Type: "expense", Name: "Impuestos y comisiones", Subcategories: []defaultSubcategorySpec{{Name: "Impuestos y comisiones"}}},
		{Type: "expense", Name: "Costos financieros", SystemKey: SystemKeyFinancingCosts, Subcategories: []defaultSubcategorySpec{
			{Name: "Intereses de préstamos", SystemKey: SystemKeyLoanInterest},
			{Name: "Seguro de desgravamen", SystemKey: SystemKeyDebtInsurance},
		}},
		{Type: "expense", Name: "Otros gastos", Subcategories: []defaultSubcategorySpec{{Name: "Otros gastos"}}},

		// Savings
		{Type: "savings", Name: "Fondo de emergencia", Subcategories: []defaultSubcategorySpec{{Name: "Fondo de emergencia"}}},
		{Type: "savings", Name: "Metas a corto plazo", Subcategories: []defaultSubcategorySpec{{Name: "Viajes"}, {Name: "Compras mayores"}}},
		{Type: "savings", Name: "Ahorro general", Subcategories: []defaultSubcategorySpec{{Name: "Ahorro general"}}},

		// Investment
		{Type: "investment", Name: "Acciones y ETFs", Subcategories: []defaultSubcategorySpec{{Name: "Acciones y ETFs"}}},
		{Type: "investment", Name: "Criptoactivos", Subcategories: []defaultSubcategorySpec{{Name: "Criptoactivos"}}},
		{Type: "investment", Name: "Renta fija y bonos", Subcategories: []defaultSubcategorySpec{{Name: "Renta fija y bonos"}}},
		{Type: "investment", Name: "Bienes raíces y otros", Subcategories: []defaultSubcategorySpec{{Name: "Bienes raíces y otros"}}},

		// Debt
		{Type: "debt", Name: "Tarjetas de crédito", Subcategories: []defaultSubcategorySpec{{Name: "Tarjetas de crédito"}}},
		{Type: "debt", Name: "Préstamos personales", Subcategories: []defaultSubcategorySpec{{Name: "Préstamos personales"}}},
		{Type: "debt", Name: "Hipoteca / Crédito vehicular", Subcategories: []defaultSubcategorySpec{{Name: "Hipoteca / Crédito vehicular"}}},
		{Type: "debt", Name: "Otras deudas", Subcategories: []defaultSubcategorySpec{{Name: "Otras deudas"}}},
	},
	"it": {
		// Income
		{Type: "income", Name: "Stipendio e salari", Subcategories: []defaultSubcategorySpec{{Name: "Stipendio principale"}, {Name: "Bonus e straordinari"}}},
		{Type: "income", Name: "Freelance e attività", Subcategories: []defaultSubcategorySpec{{Name: "Freelance e attività"}}},
		{Type: "income", Name: "Redditi da investimenti", Subcategories: []defaultSubcategorySpec{{Name: "Dividendi"}, {Name: "Interessi"}}},
		{Type: "income", Name: "Altre entrate", Subcategories: []defaultSubcategorySpec{{Name: "Altre entrate"}}},

		// Expense
		{Type: "expense", Name: "Casa", Subcategories: []defaultSubcategorySpec{{Name: "Affitto / Mutuo"}, {Name: "Utenze"}, {Name: "Internet e telefono"}, {Name: "Manutenzione"}}},
		{Type: "expense", Name: "Cibo e ristorazione", Subcategories: []defaultSubcategorySpec{{Name: "Spesa alimentare"}, {Name: "Ristoranti e bar"}}},
		{Type: "expense", Name: "Trasporti", Subcategories: []defaultSubcategorySpec{{Name: "Carburante"}, {Name: "Trasporto pubblico"}, {Name: "Manutenzione veicolo"}}},
		{Type: "expense", Name: "Salute e benessere", Subcategories: []defaultSubcategorySpec{{Name: "Medici e farmacia"}, {Name: "Palestra e sport"}}},
		{Type: "expense", Name: "Persona e tempo libero", Subcategories: []defaultSubcategorySpec{{Name: "Abbigliamento"}, {Name: "Intrattenimento"}, {Name: "Abbonamenti"}}},
		{Type: "expense", Name: "Istruzione", Subcategories: []defaultSubcategorySpec{{Name: "Istruzione"}}},
		{Type: "expense", Name: "Tasse e commissioni", Subcategories: []defaultSubcategorySpec{{Name: "Tasse e commissioni"}}},
		{Type: "expense", Name: "Costi di finanziamento", SystemKey: SystemKeyFinancingCosts, Subcategories: []defaultSubcategorySpec{
			{Name: "Interessi sui prestiti", SystemKey: SystemKeyLoanInterest},
			{Name: "Assicurazione sul debito", SystemKey: SystemKeyDebtInsurance},
		}},
		{Type: "expense", Name: "Altre spese", Subcategories: []defaultSubcategorySpec{{Name: "Altre spese"}}},

		// Savings
		{Type: "savings", Name: "Fondo di emergenza", Subcategories: []defaultSubcategorySpec{{Name: "Fondo di emergenza"}}},
		{Type: "savings", Name: "Obiettivi a breve termine", Subcategories: []defaultSubcategorySpec{{Name: "Viaggi"}, {Name: "Grandi acquisti"}}},
		{Type: "savings", Name: "Risparmi generali", Subcategories: []defaultSubcategorySpec{{Name: "Risparmi generali"}}},

		// Investment
		{Type: "investment", Name: "Azioni ed ETF", Subcategories: []defaultSubcategorySpec{{Name: "Azioni ed ETF"}}},
		{Type: "investment", Name: "Criptoasset", Subcategories: []defaultSubcategorySpec{{Name: "Criptoasset"}}},
		{Type: "investment", Name: "Reddito fisso e obbligazioni", Subcategories: []defaultSubcategorySpec{{Name: "Reddito fisso e obbligazioni"}}},
		{Type: "investment", Name: "Immobili e altro", Subcategories: []defaultSubcategorySpec{{Name: "Immobili e altro"}}},

		// Debt
		{Type: "debt", Name: "Carte di credito", Subcategories: []defaultSubcategorySpec{{Name: "Carte di credito"}}},
		{Type: "debt", Name: "Prestiti personali", Subcategories: []defaultSubcategorySpec{{Name: "Prestiti personali"}}},
		{Type: "debt", Name: "Mutuo / Prestito auto", Subcategories: []defaultSubcategorySpec{{Name: "Mutuo / Prestito auto"}}},
		{Type: "debt", Name: "Altri debiti", Subcategories: []defaultSubcategorySpec{{Name: "Altri debiti"}}},
	},
}

func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	v := s
	return &v
}

// SeedDefaultCategories inserts the English 2-level starter category catalog for a newly
// created user within the caller's transaction.
func SeedDefaultCategories(ctx context.Context, tx pgx.Tx, userID uuid.UUID, now time.Time) error {
	return seedDefaultCategories(ctx, tx, userID, now, "en")
}

// SeedDefaultCategoriesForLocale inserts the localized 2-level starter category catalog
// (falling back to English for unsupported locales) within the caller's transaction.
func SeedDefaultCategoriesForLocale(ctx context.Context, tx pgx.Tx, userID uuid.UUID, now time.Time, locale string) error {
	return seedDefaultCategories(ctx, tx, userID, now, locale)
}

func seedDefaultCategories(ctx context.Context, tx pgx.Tx, userID uuid.UUID, now time.Time, locale string) error {
	normalized := NormalizeLocale(locale)
	taxonomy, ok := defaultCategoryTaxonomies[normalized]
	if !ok {
		taxonomy = defaultCategoryTaxonomies["en"]
	}

	ts := now.UTC()
	parentOrder := make(map[string]int32)

	for _, spec := range taxonomy {
		parentOrder[spec.Type] += 10
		parentID := uuid.New()

		_, err := tx.Exec(ctx, `
			INSERT INTO categories (
				id, user_id, parent_id, name, type, sort_order, is_archived, system_key,
				created_at, updated_at, deleted_at, server_updated_at
			) VALUES ($1, $2, NULL, $3, $4, $5, FALSE, $6, $7, $7, NULL, $7)
		`, parentID, userID, spec.Name, spec.Type, parentOrder[spec.Type], nullableString(spec.SystemKey), ts)
		if err != nil {
			return fmt.Errorf("seed parent category %q (%s): %w", spec.Name, spec.Type, err)
		}

		for i, sub := range spec.Subcategories {
			childID := uuid.New()
			childOrder := int32((i + 1) * 10)
			_, err := tx.Exec(ctx, `
				INSERT INTO categories (
					id, user_id, parent_id, name, type, sort_order, is_archived, system_key,
					created_at, updated_at, deleted_at, server_updated_at
				) VALUES ($1, $2, $3, $4, $5, $6, FALSE, $7, $8, $8, NULL, $8)
			`, childID, userID, parentID, sub.Name, spec.Type, childOrder, nullableString(sub.SystemKey), ts)
			if err != nil {
				return fmt.Errorf("seed subcategory %q under %q: %w", sub.Name, spec.Name, err)
			}
		}
	}

	return nil
}
