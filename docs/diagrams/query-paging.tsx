// @live
// One page request: the caller's position, how the engine resumes from it, and
// the opaque cursor that comes back. For the filters, ordering and paging page.
// Render with: pnpm run render:diagrams query-paging
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, canvas, Line, Title } from './night';
import { Field, Fields, flow, Note, StepLine, TONE } from './kit';

export default function QueryPaging() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'stretch' }}>
              <Card id={id('request')} label="PageRequest" color={TONE.query} width={310}>
                <Title size={17}>where the caller is</Title>
                <Fields>
                  <Field name="Limit" note="rows in this page" />
                  <Field name="Offset" note="offset paging" />
                  <Field name="Cursor" note="cursor paging" />
                  <Field name="Sort, Desc" note="leads the order" />
                  <Field name="Ceiling" note="bounds a whole export" />
                  <Field name="SkipTotal" note="export only" />
                </Fields>
                <Note style={{ marginTop: 12 }}>Offset and cursor are mutually exclusive.</Note>
              </Card>

              <Card id={id('engine')} label="ExecutePages" color={TONE.query} width={400}>
                <Title size={17}>resume, read, fold, mint</Title>
                <StepLine n={1} color={TONE.query}>Require an order that ends in a column marked unique.</StepLine>
                <StepLine n={2} color={TONE.query}>Decode the cursor against this query's scope, or refuse it as stale.</StepLine>
                <StepLine n={3} color={TONE.query}>Provider reads by offset or by a keyset after the last row.</StepLine>
                <StepLine n={4} color={TONE.query}>Processors fold the page and return the state to carry.</StepLine>
                <StepLine n={5} color={TONE.query}>Mint the next cursor from the last row's sort keys.</StepLine>
              </Card>

              <Card id={id('cursor')} label="Cursor" color={TONE.store} width={310}>
                <Title size={17}>opaque, scoped token</Title>
                <Fields>
                  <Field name="profile" note="which profile" />
                  <Field name="order" note="order fingerprint" />
                  <Field name="inputs, filters" note="query scope" />
                  <Field name="keys" note="last row's sort values" />
                  <Field name="pit, scroll" note="backend snapshot" />
                  <Field name="state" note="processor memory" />
                  <Field name="now" note="pinned date math" />
                </Fields>
              </Card>
            </div>

            <Arrow from={id('request')} to={id('engine')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.query)} />
            <Arrow from={id('engine')} to={id('cursor')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.store)} />
          </>
        )}
      </Diagram>
      <div style={{ marginTop: 24 }}>
        <Note>A cursor replayed against a changed filter, param or order fails with a stale-cursor error instead of resuming from a position that no longer exists.</Note>
      </div>
    </div>
  );
}
