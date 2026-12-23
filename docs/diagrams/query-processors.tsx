// @live
// A processor chain run page by page: each processor gets the page and the
// state it returned for the previous page, and the new state rides in the
// cursor. For the processors page.
// Render with: pnpm run render:diagrams query-processors
import { Arrow, Diagram } from '@flanksource/facet';
import { Card, Chip, Chips, canvas, Line, Title } from './night';
import { Code, flow, Note, TONE } from './kit';

export default function QueryProcessors() {
  return (
    <div style={canvas(1200, '48px 48px')}>
      <Diagram className="relative">
        {(id) => (
          <>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'stretch' }}>
              <Card id={id('raw')} label="Provider page" color={TONE.query} width={230}>
                <Title size={17}>raw rows</Title>
                <Line size={13}>One page of provider rows, with its cursor keys and total.</Line>
              </Card>
              <Card id={id('first')} label="Processor 1" color={TONE.contract} width={250}>
                <Title size={17}>logs.parse</Title>
                <Line size={13}>Reads a row and nothing else, so it carries no state.</Line>
              </Card>
              <Card id={id('second')} label="Processor 2" color={TONE.contract} width={250}>
                <Title size={17}>cel.batch</Title>
                <Line size={13}>
                  Folds adjacent rows. A run still open at the end of the page is carried as <Code>state</Code> under its label.
                </Line>
              </Card>
              <Card id={id('out')} label="Served page" color={TONE.store} width={230}>
                <Title size={17}>rows + cursor</Title>
                <Line size={13}>The cursor carries every processor's state to the next request.</Line>
              </Card>
            </div>
            <div style={{ marginTop: 48, display: 'flex', justifyContent: 'space-between', alignItems: 'stretch' }}>
              <Card id={id('page')} label="Page-capable" color={TONE.contract} width={540}>
                <Title size={16}>ProcessPage(page, state)</Title>
                <Line size={13}>Implements PageProcessor. The profile can be served page by page, and a page short of its limit is refilled from the source's next pages.</Line>
                <Chips>
                  <Chip color={TONE.contract}>logs.parse</Chip>
                  <Chip color={TONE.contract}>cel.dedupe</Chip>
                  <Chip color={TONE.contract}>cel.batch</Chip>
                </Chips>
              </Card>
              <Card id={id('whole')} label="Whole result" color={TONE.external} width={540}>
                <Title size={16}>Process(result)</Title>
                <Line size={13}>Needs every row before any row is correct. The query runs in full, and a paged read of the profile is refused.</Line>
                <Chips>
                  <Chip color={TONE.external}>sqlite.merge</Chip>
                  <Chip color={TONE.external}>sqlite.recon</Chip>
                </Chips>
              </Card>
            </div>
            <Arrow from={id('raw')} to={id('first')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.query)} />
            <Arrow from={id('first')} to={id('second')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.contract)} />
            <Arrow from={id('second')} to={id('out')} startAnchor="right" endAnchor="left" path="straight" {...flow(TONE.store)} />
          </>
        )}
      </Diagram>
      <div style={{ marginTop: 24 }}>
        <Note>Processors run before aliases, ignores, row filters and columns.</Note>
      </div>
    </div>
  );
}
