CREATE INDEX payment_orders_reconciliation_due_idx
  ON payment_orders (COALESCE(reconcile_after,expires_at),id)
  WHERE status='pending';
