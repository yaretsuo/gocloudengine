ALTER TABLE users ADD COLUMN start_page text NOT NULL DEFAULT 'home'
    CHECK (start_page IN ('home', 'files'));
