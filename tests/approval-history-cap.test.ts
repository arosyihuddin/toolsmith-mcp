import { expect, test } from "bun:test";
import { clearApprovalHistory, denyApproval, listApprovals, MAX_FINISHED_APPROVALS, requestApproval } from "../src/modules/approval";

test("decided approvals are capped in memory while pending ones are kept", async () => {
  clearApprovalHistory();
  const decisions: Promise<unknown>[] = [];
  for (let i = 0; i < MAX_FINISHED_APPROVALS + 25; i++) {
    decisions.push(requestApproval({ tool: "cap_test", args: { i }, risk: "medium", requestId: i }));
  }
  // One stays pending and must survive the pruning.
  const stillPending = requestApproval({ tool: "cap_test_pending", args: {}, risk: "medium", requestId: "keep" });
  for (const approval of listApprovals().filter((a) => a.tool === "cap_test")) denyApproval(approval.id);
  await Promise.all(decisions);
  const after = listApprovals();
  expect(after.filter((a) => a.status !== "pending").length).toBe(MAX_FINISHED_APPROVALS);
  const pending = after.find((a) => a.tool === "cap_test_pending");
  expect(pending?.status).toBe("pending");
  denyApproval(pending!.id);
  await stillPending;
  clearApprovalHistory();
});
