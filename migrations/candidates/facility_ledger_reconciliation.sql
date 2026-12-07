-- M4.7.3 read-only inventory, before populated-ledger cutover. An allocation
-- in both ledgers is a review item, NEVER a proven duplicate. Power/cooling
-- scopes are preserved separately; their watts must not be summed across
-- nested scopes or compared by display name. No grants or writes to either
-- ledger, no migration eligibility and no physical-readiness assertion.
CREATE VIEW public.compute_facility_ledger_reconciliation_candidate AS
WITH global_rows AS (
    SELECT r.allocation_id,r.tenant_id,r.create_operation_id,r.domain_id,r.kind,r.domain_revision,
           r.watts,r.state,COALESCE(a.accounting_state,'UNKNOWN') AS accounting_state,
           r.signed_request_digest IS NOT NULL AS signed_provenance
    FROM public.compute_facility_capacity_reservations r
    LEFT JOIN public.compute_facility_capacity_accounting a USING(allocation_id,domain_id,kind)
), global_inventory AS (
    SELECT allocation_id,min(tenant_id) AS tenant_id,count(*) AS global_rows,
           count(*) FILTER (WHERE accounting_state<>'RELEASED') AS global_held_rows,
           count(*) FILTER (WHERE accounting_state='UNKNOWN') AS global_unknown_rows,
           count(*) FILTER (WHERE accounting_state='RELEASED') AS global_released_rows,
           count(*) FILTER (WHERE NOT signed_provenance) AS global_unsigned_rows,
           jsonb_agg(jsonb_build_object('domain_id',domain_id,'kind',kind,'revision',domain_revision,
               'watts',watts,'receipt_state',state,'accounting_state',accounting_state,
               'create_operation_id',create_operation_id,'signed_provenance',signed_provenance)
               ORDER BY domain_id COLLATE "C",kind COLLATE "C") AS global_domains
    FROM global_rows GROUP BY allocation_id
), shadow_scopes AS (
    SELECT allocation_id,facility_id,'POWER'::text AS kind,scope_kind,scope_id,''::text AS source_id,watts
    FROM ccp_thermal_shadow_candidate.power_charges
    UNION ALL
    SELECT allocation_id,facility_id,'COOLING'::text,scope_kind,
           CASE WHEN scope_kind='cdu' THEN cdu_id ELSE domain_id END,source_id,watts
    FROM ccp_thermal_shadow_candidate.charges
), shadow_scope_inventory AS (
    SELECT allocation_id,facility_id,count(*) FILTER (WHERE kind='POWER') AS power_rows,
           count(*) FILTER (WHERE kind='COOLING') AS cooling_rows,
           jsonb_agg(jsonb_build_object('kind',kind,'scope_kind',scope_kind,'scope_id',scope_id,
               'source_id',source_id,'watts',watts)
               ORDER BY kind COLLATE "C",scope_kind COLLATE "C",scope_id COLLATE "C",source_id COLLATE "C") AS scopes
    FROM shadow_scopes GROUP BY allocation_id,facility_id
), shadow_preflight_inventory AS (
    SELECT allocation_id,facility_id,count(*) AS preflight_rows
    FROM ccp_thermal_shadow_candidate.release_preflights GROUP BY allocation_id,facility_id
), shadow_inventory AS (
    SELECT r.allocation_id,r.tenant_id,r.facility_id,r.create_operation_id,r.topology_revision,
           j.topology_sha256,j.allocation_id IS NOT NULL AS joint_evidence_present,
           r.evidence_expires_at<=statement_timestamp() AS evidence_expired,
           COALESCE(s.power_rows,0) AS power_rows,COALESCE(s.cooling_rows,0) AS cooling_rows,
           COALESCE(s.scopes,'[]'::jsonb) AS scopes,COALESCE(p.preflight_rows,0) AS preflight_rows
    FROM ccp_thermal_shadow_candidate.reservations r
    LEFT JOIN ccp_thermal_shadow_candidate.joint_evidence j USING(allocation_id,facility_id)
    LEFT JOIN shadow_scope_inventory s USING(allocation_id,facility_id)
    LEFT JOIN shadow_preflight_inventory p USING(allocation_id,facility_id)
)
SELECT COALESCE(g.allocation_id,s.allocation_id) AS allocation_id,
       COALESCE(g.tenant_id,s.tenant_id) AS tenant_id,
       CASE WHEN g.allocation_id IS NOT NULL AND s.allocation_id IS NOT NULL THEN 'OVERLAP_REVIEW'
            WHEN s.allocation_id IS NOT NULL THEN 'SHADOW_ONLY_REVIEW'
            WHEN g.global_held_rows=0 THEN 'GLOBAL_RELEASED_HISTORY'
            ELSE 'GLOBAL_ONLY_REVIEW' END AS disposition,
       COALESCE(g.global_rows,0) AS global_rows,COALESCE(g.global_held_rows,0) AS global_held_rows,
       COALESCE(g.global_unknown_rows,0) AS global_unknown_rows,COALESCE(g.global_released_rows,0) AS global_released_rows,
       COALESCE(g.global_unsigned_rows,0) AS global_unsigned_rows,COALESCE(g.global_domains,'[]'::jsonb) AS global_domains,
       s.allocation_id IS NOT NULL AS shadow_hold_present,s.facility_id AS shadow_facility_id,
       s.create_operation_id AS shadow_create_operation_id,s.topology_revision AS shadow_topology_revision,
       s.topology_sha256 AS shadow_topology_digest,s.joint_evidence_present AS shadow_joint_evidence_present,
       s.evidence_expired AS shadow_evidence_expired,COALESCE(s.power_rows,0) AS shadow_power_rows,
       COALESCE(s.cooling_rows,0) AS shadow_cooling_rows,COALESCE(s.scopes,'[]'::jsonb) AS shadow_scopes,
       COALESCE(s.preflight_rows,0) AS shadow_preflight_rows
FROM global_inventory g FULL JOIN shadow_inventory s USING(allocation_id);
REVOKE ALL ON public.compute_facility_ledger_reconciliation_candidate FROM PUBLIC;
