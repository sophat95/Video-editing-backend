-- +goose Up
-- Digital products (QT-08 §10, mảng 2): catalog, versioned .zip files in the private products bucket, course lessons.
-- status: draft (Nháp, chưa bán) → active (Đang bán) ⇄ inactive (Ngừng bán). Ngừng bán never revokes buyers (BR-11).
CREATE TABLE products (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    slug               TEXT        NOT NULL CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(slug) BETWEEN 3 AND 60),
    name               TEXT        NOT NULL CHECK (length(name) BETWEEN 1 AND 120),
    type               TEXT        NOT NULL CHECK (type IN ('plugin', 'skill', 'template', 'course')),
    price_vnd          BIGINT      NOT NULL CHECK (price_vnd > 0 AND price_vnd <= 100000000),
    supported_software TEXT        NOT NULL DEFAULT '',
    description        TEXT        NOT NULL DEFAULT '',
    group_link         TEXT        NOT NULL DEFAULT '',
    status             TEXT        NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'active', 'inactive')),
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_products_slug ON products (slug);
CREATE INDEX idx_products_status ON products (status);

-- One row per packaged version (BR-09). pending = upload URL issued; ready = file present and sha256 verified.
CREATE TABLE product_versions (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    product_id   UUID        NOT NULL REFERENCES products(id),
    semver       TEXT        NOT NULL CHECK (semver ~ '^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$'),
    s3_key       TEXT        NOT NULL,
    size_bytes   BIGINT      NOT NULL CHECK (size_bytes > 0),
    sha256       TEXT        NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    tested_on    TEXT        NOT NULL DEFAULT '',
    notes        TEXT        NOT NULL DEFAULT '',
    status       TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ready', 'failed')),
    error        TEXT,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    uploaded_at  TIMESTAMPTZ
);
CREATE UNIQUE INDEX uniq_product_versions_product_id_semver ON product_versions (product_id, semver);

-- Course lessons: links to unlisted videos (GD-03); the order is position.
CREATE TABLE course_lessons (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    product_id       UUID        NOT NULL REFERENCES products(id),
    position         SMALLINT    NOT NULL CHECK (position >= 1),
    title            TEXT        NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    video_url        TEXT        NOT NULL,
    duration_minutes SMALLINT    NOT NULL DEFAULT 0 CHECK (duration_minutes BETWEEN 0 AND 600),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_course_lessons_product_id_position ON course_lessons (product_id, position);

-- +goose Down
DROP TABLE course_lessons;
DROP TABLE product_versions;
DROP TABLE products;
