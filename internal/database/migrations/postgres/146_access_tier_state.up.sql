CREATE TABLE IF NOT EXISTS access_tier_state (
  singleton   BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
  tier        SMALLINT NOT NULL DEFAULT 0 CHECK (tier BETWEEN 0 AND 2),
  mau         BIGINT NOT NULL DEFAULT 0 CHECK (mau >= 0),
  streak      SMALLINT NOT NULL DEFAULT 0 CHECK (streak >= 0),
  observed_on DATE NOT NULL,
  computed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

INSERT INTO access_tier_state (singleton, observed_on)
VALUES (TRUE, CURRENT_DATE)
ON CONFLICT (singleton) DO NOTHING;
