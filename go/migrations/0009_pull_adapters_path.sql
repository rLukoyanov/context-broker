-- Local OpenSpec adapter stores the project path instead of an HTTP URL.
ALTER TABLE pull_adapters ADD COLUMN IF NOT EXISTS path text NOT NULL DEFAULT '';
