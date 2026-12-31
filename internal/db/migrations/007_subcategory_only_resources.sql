-- Make parent categories pure groupers: every parent category that has no active
-- (non-deleted) subcategories OR has direct references in domain tables gets a
-- same-named subcategory, and all direct references are moved to that subcategory.
-- Both updated_at and server_updated_at are bumped so offline-first clients pull
-- the migrated state on their next sync and do not overwrite it via LWW.

CREATE TEMP TABLE _cat_migration_targets ON COMMIT DROP AS
SELECT
    p.id AS parent_id,
    p.user_id,
    p.name,
    p.type,
    p.is_archived,
    EXISTS (
        SELECT 1
        FROM categories ch
        WHERE ch.parent_id = p.id
          AND ch.user_id = p.user_id
          AND ch.deleted_at IS NULL
    ) AS has_any_child
FROM categories p
WHERE p.parent_id IS NULL
  AND p.deleted_at IS NULL
  AND (
      NOT EXISTS (
          SELECT 1
          FROM categories ch
          WHERE ch.parent_id = p.id
            AND ch.user_id = p.user_id
            AND ch.deleted_at IS NULL
      )
      OR EXISTS (
          SELECT 1 FROM annual_plans ap
          WHERE ap.user_id = p.user_id AND ap.category_id = p.id AND ap.deleted_at IS NULL
      )
      OR EXISTS (
          SELECT 1 FROM transactions tx
          WHERE tx.user_id = p.user_id AND tx.category_id = p.id AND tx.deleted_at IS NULL
      )
      OR EXISTS (
          SELECT 1 FROM recurring_templates rt
          WHERE rt.user_id = p.user_id AND rt.category_id = p.id AND rt.deleted_at IS NULL
      )
      OR EXISTS (
          SELECT 1 FROM debt_profiles dp
          WHERE dp.user_id = p.user_id
            AND dp.deleted_at IS NULL
            AND (
                dp.principal_category_id = p.id
                OR dp.interest_category_id = p.id
                OR dp.insurance_category_id = p.id
            )
      )
      OR EXISTS (
          SELECT 1
          FROM monthly_closings mc,
               jsonb_array_elements(
                   CASE WHEN jsonb_typeof(mc.items_json) = 'array' THEN mc.items_json ELSE '[]'::jsonb END
               ) AS elem
          WHERE mc.user_id = p.user_id
            AND mc.deleted_at IS NULL
            AND (elem->>'category_id') = p.id::text
      )
  );

CREATE TEMP TABLE _cat_migration_map ON COMMIT DROP AS
SELECT
    t.parent_id,
    t.user_id,
    t.name,
    t.type,
    t.is_archived,
    t.has_any_child,
    COALESCE(
        (
            SELECT c.id
            FROM categories c
            WHERE c.user_id = t.user_id
              AND c.parent_id = t.parent_id
              AND c.deleted_at IS NULL
              AND LOWER(TRIM(c.name)) = LOWER(TRIM(t.name))
            ORDER BY c.is_archived ASC, c.sort_order ASC, c.created_at ASC
            LIMIT 1
        ),
        gen_random_uuid()
    ) AS sub_id,
    EXISTS (
        SELECT 1
        FROM categories c
        WHERE c.user_id = t.user_id
          AND c.parent_id = t.parent_id
          AND c.deleted_at IS NULL
          AND LOWER(TRIM(c.name)) = LOWER(TRIM(t.name))
    ) AS sub_exists
FROM _cat_migration_targets t;

-- 1. Create missing same-named subcategories.
INSERT INTO categories (
    id,
    user_id,
    parent_id,
    name,
    type,
    sort_order,
    is_archived,
    created_at,
    updated_at,
    deleted_at,
    server_updated_at
)
SELECT
    m.sub_id,
    m.user_id,
    m.parent_id,
    m.name,
    m.type,
    CASE WHEN m.has_any_child THEN 0 ELSE 10 END,
    m.is_archived,
    NOW(),
    NOW(),
    NULL,
    NOW()
FROM _cat_migration_map m
WHERE NOT m.sub_exists;

-- 2. Reassign direct annual_plans references.
UPDATE annual_plans ap
SET
    category_id = m.sub_id,
    updated_at = GREATEST(ap.updated_at + interval '1 millisecond', NOW()),
    server_updated_at = NOW()
FROM _cat_migration_map m
WHERE ap.user_id = m.user_id
  AND ap.category_id = m.parent_id
  AND ap.deleted_at IS NULL;

-- 3. Reassign direct transactions references.
UPDATE transactions tx
SET
    category_id = m.sub_id,
    updated_at = GREATEST(tx.updated_at + interval '1 millisecond', NOW()),
    server_updated_at = NOW()
FROM _cat_migration_map m
WHERE tx.user_id = m.user_id
  AND tx.category_id = m.parent_id
  AND tx.deleted_at IS NULL;

-- 4. Reassign direct recurring_templates references.
UPDATE recurring_templates rt
SET
    category_id = m.sub_id,
    updated_at = GREATEST(rt.updated_at + interval '1 millisecond', NOW()),
    server_updated_at = NOW()
FROM _cat_migration_map m
WHERE rt.user_id = m.user_id
  AND rt.category_id = m.parent_id
  AND rt.deleted_at IS NULL;

-- 5. Reassign direct debt_profiles references (principal, interest, insurance).
UPDATE debt_profiles dp
SET
    principal_category_id = COALESCE(mp.sub_id, dp.principal_category_id),
    interest_category_id = COALESCE(mi.sub_id, dp.interest_category_id),
    insurance_category_id = COALESCE(ms.sub_id, dp.insurance_category_id),
    updated_at = GREATEST(dp.updated_at + interval '1 millisecond', NOW()),
    server_updated_at = NOW()
FROM debt_profiles d
LEFT JOIN _cat_migration_map mp
  ON mp.user_id = d.user_id AND mp.parent_id = d.principal_category_id
LEFT JOIN _cat_migration_map mi
  ON mi.user_id = d.user_id AND mi.parent_id = d.interest_category_id
LEFT JOIN _cat_migration_map ms
  ON ms.user_id = d.user_id AND ms.parent_id = d.insurance_category_id
WHERE dp.id = d.id
  AND d.deleted_at IS NULL
  AND (mp.sub_id IS NOT NULL OR mi.sub_id IS NOT NULL OR ms.sub_id IS NOT NULL);

-- 6. Reassign category_id entries inside monthly_closings.items_json.
UPDATE monthly_closings mc
SET
    items_json = (
        SELECT COALESCE(
            jsonb_agg(
                CASE
                    WHEN (elem ? 'category_id')
                         AND m.sub_id IS NOT NULL
                    THEN jsonb_set(elem, '{category_id}', to_jsonb(m.sub_id::text), false)
                    ELSE elem
                END
                ORDER BY ord
            ),
            '[]'::jsonb
        )
        FROM jsonb_array_elements(mc.items_json) WITH ORDINALITY AS t(elem, ord)
        LEFT JOIN _cat_migration_map m
          ON m.user_id = mc.user_id
         AND (elem->>'category_id') = m.parent_id::text
    ),
    updated_at = GREATEST(mc.updated_at + interval '1 millisecond', NOW()),
    server_updated_at = NOW()
WHERE mc.deleted_at IS NULL
  AND jsonb_typeof(mc.items_json) = 'array'
  AND EXISTS (
      SELECT 1
      FROM jsonb_array_elements(mc.items_json) AS elem
      JOIN _cat_migration_map m
        ON m.user_id = mc.user_id
       AND (elem->>'category_id') = m.parent_id::text
  );
