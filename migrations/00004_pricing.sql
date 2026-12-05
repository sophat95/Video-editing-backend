-- +goose Up
-- Skill 02 (QT-03): rate card, portfolio links per niche, and the proposal of each Gate 2 attempt.
-- rate_cards replaces knowledge_base/rate_card.json. niche NULL = package not mapped to a niche yet
-- (Content Engine, QT-03 Q-01), so Skill 02 never prices a job with it.
CREATE TABLE rate_cards (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name            TEXT          NOT NULL,
    niche           TEXT          CHECK (niche IN ('UI Motion', 'VFX / Blender 3D', 'Real Estate', 'Talking Head')),
    unit            TEXT          NOT NULL CHECK (unit IN ('video', 'month')),
    price_low       NUMERIC(10, 2) NOT NULL CHECK (price_low > 0),
    price_high      NUMERIC(10, 2) NOT NULL,
    standard_desc   TEXT          NOT NULL DEFAULT '',
    pro_desc        TEXT          NOT NULL DEFAULT '',
    standard_days   SMALLINT      NOT NULL DEFAULT 5 CHECK (standard_days BETWEEN 1 AND 90),
    pro_days        SMALLINT      NOT NULL DEFAULT 7 CHECK (pro_days BETWEEN 1 AND 90),
    rush_rate       NUMERIC(4, 2) NOT NULL DEFAULT 0.35 CHECK (rush_rate >= 0),
    revision_fee    NUMERIC(10, 2) NOT NULL DEFAULT 40 CHECK (revision_fee >= 0),
    free_revisions  SMALLINT      NOT NULL DEFAULT 2 CHECK (free_revisions >= 0),
    created_at      TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    CHECK (price_high >= price_low)
);
CREATE UNIQUE INDEX uniq_rate_cards_name ON rate_cards (name);
-- One package per niche (QT-03 step 3 maps a niche to exactly one package).
CREATE UNIQUE INDEX uniq_rate_cards_niche ON rate_cards (niche) WHERE niche IS NOT NULL;

-- BR-02 ranges, editable by the CEO afterwards. BR-04 Rush +35%, BR-05 2 free revisions then $40.
INSERT INTO rate_cards (name, niche, unit, price_low, price_high, standard_desc, pro_desc) VALUES
    ('SaaS Launchpad UI Motion', 'UI Motion', 'video', 800, 2200, 'Dựng 1 video, UI motion + chữ động, nhạc nền', 'Như Standard, thêm UI motion nâng cao và chuyển cảnh 3D nhẹ'),
    ('Real Estate 3D/VFX', 'Real Estate', 'video', 250, 600, 'Dựng 1 video căn, chỉnh màu, chữ giới thiệu', 'Như Standard, thêm VFX nâng cao (bay camera 3D, chú thích không gian)'),
    ('Content Engine', NULL, 'month', 1500, 2400, 'Gói nội dung hằng tháng', 'Gói nội dung hằng tháng, nhiều video hơn');

-- Portfolio links per niche (replaces knowledge_base/portfolio_links.json). BR-08: only the job's niche.
CREATE TABLE portfolio_links (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    niche       TEXT        NOT NULL CHECK (niche IN ('UI Motion', 'VFX / Blender 3D', 'Real Estate', 'Talking Head')),
    title       TEXT        NOT NULL,
    url         TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_portfolio_links_niche ON portfolio_links (niche);
CREATE UNIQUE INDEX uniq_portfolio_links_niche_url ON portfolio_links (niche, url);

-- One row per Gate 2 report. final/price/s3_key are filled when the CEO selects a package (D5-03).
CREATE TABLE proposals (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id         UUID          NOT NULL REFERENCES projects(id),
    attempt            SMALLINT      NOT NULL,
    rate_card_id       UUID          REFERENCES rate_cards(id),
    tiers              JSONB         NOT NULL DEFAULT '[]'::jsonb,
    draft              TEXT          NOT NULL,
    needs_manual_price BOOLEAN       NOT NULL DEFAULT FALSE,
    final              TEXT,
    package            TEXT,
    price_usd          NUMERIC(10, 2),
    manual_price       BOOLEAN       NOT NULL DEFAULT FALSE,
    s3_key             TEXT,
    finalized_at       TIMESTAMPTZ,
    created_at         TIMESTAMPTZ   NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_proposals_project_id_attempt ON proposals (project_id, attempt);

-- +goose Down
DROP TABLE proposals;
DROP TABLE portfolio_links;
DROP TABLE rate_cards;
