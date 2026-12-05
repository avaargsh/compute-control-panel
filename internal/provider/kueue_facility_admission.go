package provider

import "encoding/json"

// Only the native check name and state are needed for this read-only
// projection. No controller-owned podSetUpdates or status writes are made.
type kueueCheckState struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// AssessFacilityAdmissionPending accepts only a suspended Job with explicitly
// reserved quota, a pending configured check and an observed empty Pod list.
// checkName and clusterQueue must come from trusted configuration, not a
// workload label. This is a structural candidate, not a trusted attestation,
// permission to publish Ready, or evidence of physical device placement.
func AssessFacilityAdmissionPending(e KueueJobEvidence, checkName, clusterQueue string) error {
	stage, err := AssessKueueJobObservation(e)
	if err != nil || stage != KueueUnproven ||
		!validKubeName(checkName) || !validKubeName(clusterQueue) ||
		!validKubernetesRef(e.Job) || !validKubernetesRef(e.KueueWorkload) ||
		e.Job.UID == e.KueueWorkload.UID ||
		!opaqueResourceVersion(e.Job.ResourceVersion) || !opaqueResourceVersion(e.KueueWorkload.ResourceVersion) ||
		!e.JobSuspended || !e.PodAbsenceObserved || !e.KueueQuotaReserved || e.KueueAdmitted ||
		e.KueueClusterQueue != clusterQueue ||
		e.KueueAdmissionCondition.Status != "False" || e.KueueAdmissionCondition.Reason != "AdmissionCheckPending" ||
		!conditionObserved(e.KueueEvictedCondition) || !conditionObserved(e.KueuePreemptedCondition) ||
		e.KueueEvictedCondition.Status == "Unknown" || e.KueuePreemptedCondition.Status == "Unknown" ||
		evictedOrPreempted(e) {
		return ErrInvalidKueueObservation
	}
	var checks []kueueCheckState
	if err := json.Unmarshal([]byte(e.KueueAdmissionChecksJSON), &checks); err != nil {
		return ErrInvalidKueueObservation
	}
	seen := make(map[string]bool, len(checks))
	for _, check := range checks {
		if !validKubeName(check.Name) || seen[check.Name] {
			return ErrInvalidKueueObservation
		}
		seen[check.Name] = true
		// Another check in Retry/Rejected or an unknown state must not
		// be treated as a valid pre-admission snapshot.
		if check.State != "Ready" && check.State != "Pending" {
			return ErrInvalidKueueObservation
		}
		if check.Name == checkName && check.State != "Pending" {
			return ErrInvalidKueueObservation
		}
	}
	if !seen[checkName] {
		return ErrInvalidKueueObservation
	}
	return nil
}
