import { afterEach, expect, it } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import { WorkloadDetail } from "./WorkloadDetail";
import { projectWorkloadDetail } from "./workload-detail";

afterEach(cleanup);
const scope = { projectID: "project-a", workloadID: "workload-a" };
const response = {
  workload: { workload_id: "workload-a", project_id: "project-a", desired_generation: 2, version: 4, desired_state: "DELETE_REQUESTED", observed_phase: "RELEASING", latest_allocation_id: "allocation-a", created_at: "2026-12-04T00:00:00Z", updated_at: "2026-12-04T00:01:00Z" },
  allocations: [{ allocation_id: "allocation-a", provider_id: "provider-a", pool_id: "pool-a", desired_generation: 1, phase: "RELEASING", version: 2 }],
  operations: [
    { compute_operation_id: "op-old", provider_id: "provider-a", allocation_id: "allocation-a", operation_kind: "CREATE", desired_generation: 1, version: 2, status: "UNKNOWN" },
    { compute_operation_id: "op-delete", provider_id: "provider-a", operation_kind: "DELETE", desired_generation: 2, version: 3, status: "SUCCEEDED" },
  ],
  history_truncated: false,
};

it("renders separate persisted states and preserves old UNKNOWN without inferring release", () => {
  render(<WorkloadDetail detail={projectWorkloadDetail(response, scope)} />);
  expect(within(screen.getByRole("region", { name: "Workload 持久化状态" })).getByText("RELEASING")).toBeInTheDocument();
  const history = within(screen.getByRole("region", { name: "Operation History" }));
  expect(history.getByText("op-old")).toBeInTheDocument();
  expect(history.getByText("UNKNOWN")).toBeInTheDocument();
  expect(history.getByText("SUCCEEDED")).toBeInTheDocument();
  expect(within(screen.getByRole("region", { name: "独立执行证据" })).getAllByText("UNKNOWN")).toHaveLength(6);
  expect(screen.queryByRole("button")).not.toBeInTheDocument();
});
it("distinguishes truncated history and an unresolved allocation reference from empty history", () => {
  render(<WorkloadDetail detail={projectWorkloadDetail({ ...response, allocations: [], operations: [], history_truncated: true }, scope)} />);
  expect(screen.getByText("历史记录已截断")).toBeInTheDocument();
  expect(screen.getByText("历史截断，关联未验证")).toBeInTheDocument();
  expect(screen.getByText("当前响应未包含 Allocation 历史")).toBeInTheDocument();
  expect(screen.getByText("当前响应未包含 Operation 历史")).toBeInTheDocument();
});
