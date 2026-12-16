package httpapi

import (
	"errors"
	"sort"
)

// effectiveWorkloadListPrincipal validates a fresh, independently authorized
// project set against the authenticated directory grants. The result is for
// both the cursor binding and repository query. This helper never grants
// authorization: callers must obtain projects from the policy authority.
func effectiveWorkloadListPrincipal(principal WorkloadPrincipal, projects []string) (WorkloadPrincipal, error) {
	denied := errors.New("invalid effective Workload list scope")
	if !validWorkloadListCursorID(principal.TenantID) || !validWorkloadListCursorID(principal.Subject) || !validWorkloadListCursorID(principal.Service) || len(projects) == 0 || len(projects) > 256 {
		return WorkloadPrincipal{}, denied
	}
	grants := make(map[string]bool, len(principal.ProjectIDs))
	for _, project := range principal.ProjectIDs {
		if !validWorkloadListCursorID(project) {
			return WorkloadPrincipal{}, denied
		}
		grants[project] = true
	}
	seen := make(map[string]bool, len(projects))
	effective := make([]string, 0, len(projects))
	for _, project := range projects {
		if !validWorkloadListCursorID(project) || !grants[project] {
			return WorkloadPrincipal{}, denied
		}
		if !seen[project] {
			seen[project] = true
			effective = append(effective, project)
		}
	}
	sort.Strings(effective)
	principal.ProjectIDs = effective
	return principal, nil
}
