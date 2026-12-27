import { Modal, SqlQueryPlan } from "@flanksource/clicky-ui";
import { useQuery } from "@tanstack/react-query";
import { estimatePlan, statementOf, type TraceRow } from "./connectionTraceApi";

/** The plan SQL Server estimates for a traced statement, which it does not run. */
export function TracePlan({ id, row, onClose }: { id: string; row: TraceRow; onClose: () => void }) {
  const plan = useQuery({
    queryKey: ["trace-plan", id, row.database, statementOf(row)],
    queryFn: () => estimatePlan(id, row),
    staleTime: Infinity,
    retry: false,
  });
  return (
    <Modal open onClose={onClose} title="Estimated execution plan" size="2xl" closeOnEsc>
      {plan.isPending ? <p role="status">Estimating the plan…</p> : null}
      {plan.error ? (
        <p role="alert" className="text-sm text-destructive">
          {plan.error.message}
        </p>
      ) : null}
      {plan.data ? <SqlQueryPlan plan={plan.data.parsed} planXml={plan.data.plan} /> : null}
    </Modal>
  );
}
