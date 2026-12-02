-- Optimize exact historical receipt correlation without changing its identity
-- or ambiguity semantics. Duplicate Claim/Pod identities remain detectable
-- by the reader (ORDER BY delete_operation_id LIMIT 2).
-- Historical migrations are unchanged. This index is not release authority.

CREATE INDEX kueue_predelete_dra_receipt_lookup_idx
    ON public.kueue_job_pre_delete_dra_snapshots
       (namespace, tenant_id, provider_id, claim_name, claim_uid, pod_uid, delete_operation_id);
