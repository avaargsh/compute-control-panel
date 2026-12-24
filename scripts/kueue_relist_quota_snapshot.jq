# Disposable CPU-only Kueue observation, never a resource release authority.
def reserved: any(.status.conditions[]?; .type == "QuotaReserved" and .status == "True");
def admitted: any(.status.conditions[]?; .type == "Admitted" and .status == "True");
def assignments: .status.admission.podSetAssignments | sort_by(.name);
($w.items | map(select(.metadata.uid == $uid))) as $target |
($w.items | map(select(.status.admission.clusterQueue == $q.metadata.name and .metadata.uid != $uid) |
  select(reserved or admitted) |
  {uid:.metadata.uid,reserved:reserved,admitted:admitted,assignments:assignments}) | sort_by(.uid)) as $others |
select($w.kind == "WorkloadList" and $w.apiVersion == "kueue.x-k8s.io/v1beta1" and
  ($w.metadata.continue // "") == "" and ($w.items | type == "array") and
  $q.metadata.uid == $q2.metadata.uid and $q.metadata.resourceVersion == $q2.metadata.resourceVersion and
  ($q.metadata.uid | type == "string" and length > 0) and
  ($q.metadata.resourceVersion | type == "string" and length > 0) and
  ($w.metadata.resourceVersion | type == "string" and length > 0) and
  ($q.status.admittedWorkloads | type == "number") and ($q.status.reservingWorkloads | type == "number") and
  all($others[]; (.uid | type == "string" and length > 0) and (.assignments | length > 0))) |
select(if $phase == "before" then
  ($target | length == 1 and .[0].metadata.namespace == $ns and
   .[0].status.admission.clusterQueue == $q.metadata.name and (.[0] | reserved and admitted) and
   any(.[0].metadata.ownerReferences[]?; .kind == "Job" and .uid == $job) and
   any(.[0].status.admission.podSetAssignments[]?; (.resourceUsage | type == "object" and length > 0)))
  elif $phase == "after" then ($target | length == 0) else false end) |
{queue_uid:$q.metadata.uid,queue_rv:$q.metadata.resourceVersion,workload_list_rv:$w.metadata.resourceVersion,
 workload_uid:$uid,job_uid:$job,admitted_workloads:$q.status.admittedWorkloads,
 reserving_workloads:$q.status.reservingWorkloads,other_reservations:$others,
 target_assignments:(if $phase == "before" then ($target[0] | assignments) else [] end),phase:$phase}
