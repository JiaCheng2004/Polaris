ALTER TABLE hard_budget_reservations
    ADD COLUMN dispatched_at TIMESTAMPTZ;

ALTER TABLE hard_budget_reservations
    ADD CONSTRAINT hard_budget_reservations_dispatch_state_check CHECK (
        dispatched_at IS NULL
        OR (dispatched_at >= created_at AND state <> 'released')
    );

CREATE INDEX hard_budget_reservations_dispatched_expiry_idx
    ON hard_budget_reservations (expires_at, id)
    WHERE state = 'held' AND dispatched_at IS NOT NULL;
