CREATE TABLE IF NOT EXISTS integration.student_registry_ids (
    registry TEXT NOT NULL CHECK (LENGTH(TRIM(registry)) > 0),
    external_id TEXT NOT NULL CHECK (LENGTH(TRIM(external_id)) > 0),
    student_id BIGINT NOT NULL REFERENCES integration.students(student_id),

    PRIMARY KEY (registry, external_id),
    UNIQUE (registry, student_id)
);
