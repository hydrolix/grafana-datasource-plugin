import { test, expect } from '@grafana/plugin-e2e';
import { Page } from '@playwright/test';
// @ts-ignore
import { captureRequestsAndResponses, closeWhatsNewDialog, ConfigPageSteps } from './helpers';
import { DashboardBuilder } from './dashboardBuilder';

/**
 * A panel warns when an ad hoc filter applies nowhere (adhoc-filter-skip-notice).
 * `$__adHocFilter` leaves out a filter whose column the queried table lacks. When
 * the dashboard's ad hoc table lacks the column too, the panel's header shows a
 * warning naming the key. A filter left out by design — the ad hoc table has the
 * column, this panel's table does not — stays silent. The SQL does not change, so
 * the counts below are the unfiltered ones wherever a filter is left out.
 *
 * Each worker creates its own tables. The first two tests use preset filters and
 * do not depend on how long column maps are reused; the third removes a name with
 * the dashboard open and waits for the backend's one-minute key map to expire.
 */

const RUN = Date.now();
const LOGS = `e2e.skip_notice_logs_${RUN}`;
const OTHER = `e2e.skip_notice_other_${RUN}`;
const REMOVAL = `e2e.skip_notice_removal_${RUN}`;
const DASHBOARD_FROM = '2025-04-19T00:00:00.000Z';
const DASHBOARD_TO = '2025-04-20T00:00:00.000Z';
const BACKEND_KEYS_TTL_MS = 60_000;

async function clickhouse(sql: string): Promise<void> {
  const host = process.env.E2E_CLICKHOUSE_HTTP_HOST ?? process.env.CLICKHOUSE_HOSTNAME ?? 'clickhouse-server';
  const username = process.env.CLICKHOUSE_USERNAME ?? 'testuser';
  const password = process.env.CLICKHOUSE_PASSWORD ?? 'testpass';
  const res = await fetch(`http://${host}:8123/`, {
    method: 'POST',
    headers: { Authorization: 'Basic ' + Buffer.from(`${username}:${password}`).toString('base64') },
    body: sql,
  });
  if (!res.ok) {
    throw new Error(`ClickHouse HTTP query failed (${res.status}): ${await res.text()}`);
  }
}

interface WireRequest {
  queries?: Array<{ refId: string; rawSql?: string }>;
}
interface WireFrame {
  schema?: { meta?: { notices?: Array<{ text: string }> } };
  data?: { values?: unknown[][] };
}
interface WireResponse {
  results?: Record<string, { frames?: WireFrame[] }>;
}

/** The latest answer to the panel query on `table`: its count and its notices' text. */
function latestPanel(
  requests: string[],
  responses: string[],
  table: string
): { count?: number; notices: string[] } | undefined {
  for (let i = requests.length - 1; i >= 0; i--) {
    try {
      const req = JSON.parse(requests[i]) as WireRequest;
      const query = (req.queries ?? []).find(
        (q) => q.rawSql?.includes(`FROM ${table} `) && q.rawSql.includes('$__adHocFilter')
      );
      if (!query) {
        continue;
      }
      const frames = (JSON.parse(responses[i]) as WireResponse).results?.[query.refId]?.frames ?? [];
      const count = frames[0]?.data?.values?.[0]?.[0];
      return {
        count: count === undefined ? undefined : Number(count),
        notices: frames.flatMap((f) => f.schema?.meta?.notices ?? []).map((n) => n.text),
      };
    } catch {
      continue;
    }
  }
  return undefined;
}

async function createAdHocDatasource(
  page: Page,
  name: string,
  createDataSourceConfigPage: Parameters<ConfigPageSteps['createDatasourceConfigPage']>[1]
) {
  const steps = new ConfigPageSteps(page);
  const dsConfigPage = await steps.createDatasourceConfigPage(name, createDataSourceConfigPage);
  await steps.fillTestHttpDatasource();
  await steps.configPageLocator.additionalSettingsExpandable().click({ force: true });
  await steps.configPageLocator.defaultDatabase().fill('e2e');
  await steps.configPageLocator.adHocTableVariable().fill('table');
  await steps.saveSuccess(dsConfigPage);
  const { uid, type } = dsConfigPage.datasource;
  return { uid, type };
}

const countPanel = (table: string) => `SELECT count() AS cnt FROM ${table} WHERE $__adHocFilter()`;
const warningFor = (key: string) => new RegExp(`Ad hoc filters? .*"${key}".* not applied`);

test.beforeAll(async () => {
  const rows = `('2025-04-19 10:00:00', 'WireReaderBot'), ('2025-04-19 10:05:00', 'WireReaderBot'), ('2025-04-19 10:10:00', 'Mozilla')`;
  await clickhouse(`CREATE TABLE ${LOGS} (ts DateTime64(3, 'UTC'), UA String) ENGINE = MergeTree() ORDER BY ts`);
  await clickhouse(`INSERT INTO ${LOGS} VALUES ${rows}`);
  await clickhouse(`CREATE TABLE ${OTHER} (ts DateTime64(3, 'UTC'), status String) ENGINE = MergeTree() ORDER BY ts`);
  await clickhouse(`INSERT INTO ${OTHER} VALUES ('2025-04-19 10:00:00', 'ok'), ('2025-04-19 10:05:00', 'ok')`);
  await clickhouse(
    `CREATE TABLE ${REMOVAL} (ts DateTime64(3, 'UTC'), UA String, userAgent String ALIAS UA) ENGINE = MergeTree() ORDER BY ts`
  );
  await clickhouse(`INSERT INTO ${REMOVAL} VALUES ${rows}`);
});

test.afterAll(async () => {
  for (const table of [LOGS, OTHER, REMOVAL]) {
    await clickhouse(`DROP TABLE IF EXISTS ${table}`);
  }
});

test('a filter on a column the ad hoc table lacks warns on the panel', async ({
  page,
  createDataSourceConfigPage,
  gotoDashboardPage,
  context,
}) => {
  const datasource = await createAdHocDatasource(page, 'adhoc skip notice warns', createDataSourceConfigPage);
  const { uid } = await new DashboardBuilder(page, datasource)
    .withTitle(`adhoc-skip-notice-warns-${Date.now()}`)
    .addCustomVariable({ name: 'table', query: LOGS })
    .addAdHocVariable({ name: 'Filters', filters: [{ key: 'ghost', operator: '=', value: 'x' }] })
    .addPanel({ title: 'logs', rawSql: countPanel(LOGS) })
    .withTimeRange(DASHBOARD_FROM, DASHBOARD_TO)
    .create();

  const { requests, responses } = await captureRequestsAndResponses(context);
  await gotoDashboardPage({ uid });
  await closeWhatsNewDialog(page);

  await expect.poll(() => latestPanel(requests, responses, LOGS)?.count, { timeout: 30_000 }).toBe(3);
  const notices = latestPanel(requests, responses, LOGS)?.notices ?? [];
  expect(notices).toHaveLength(1);
  expect(notices[0]).toMatch(warningFor('ghost'));
  expect(notices[0]).toContain(LOGS);
  expect(notices[0]).not.toContain('"x"');

  await expect(page.getByRole('button', { name: warningFor('ghost') })).toBeVisible({ timeout: 15_000 });
});

test('a filter left out by design stays silent', async ({
  page,
  createDataSourceConfigPage,
  gotoDashboardPage,
  context,
}) => {
  const datasource = await createAdHocDatasource(page, 'adhoc skip notice silent', createDataSourceConfigPage);
  const { uid } = await new DashboardBuilder(page, datasource)
    .withTitle(`adhoc-skip-notice-silent-${Date.now()}`)
    .addCustomVariable({ name: 'table', query: LOGS })
    .addAdHocVariable({ name: 'Filters', filters: [{ key: 'UA', operator: '=', value: 'Mozilla' }] })
    .addPanel({ title: 'logs', rawSql: countPanel(LOGS) })
    .addPanel({ title: 'other', rawSql: countPanel(OTHER) })
    .withTimeRange(DASHBOARD_FROM, DASHBOARD_TO)
    .create();

  const { requests, responses } = await captureRequestsAndResponses(context);
  await gotoDashboardPage({ uid });
  await closeWhatsNewDialog(page);

  // The filter applies on the ad hoc table, and is left out of the other one.
  await expect.poll(() => latestPanel(requests, responses, LOGS)?.count, { timeout: 30_000 }).toBe(1);
  await expect.poll(() => latestPanel(requests, responses, OTHER)?.count, { timeout: 30_000 }).toBe(2);
  expect(latestPanel(requests, responses, LOGS)?.notices).toEqual([]);
  expect(latestPanel(requests, responses, OTHER)?.notices).toEqual([]);
  await expect(page.getByRole('button', { name: /not applied/ })).toHaveCount(0);
});

test('a name removed while the dashboard is open stops filtering and the panel says so', async ({
  page,
  createDataSourceConfigPage,
  gotoDashboardPage,
  context,
}, testInfo) => {
  testInfo.setTimeout(240_000);
  const datasource = await createAdHocDatasource(page, 'adhoc skip notice removal', createDataSourceConfigPage);
  const { uid } = await new DashboardBuilder(page, datasource)
    .withTitle(`adhoc-skip-notice-removal-${Date.now()}`)
    .addCustomVariable({ name: 'table', query: REMOVAL })
    .addAdHocVariable({ name: 'Filters', filters: [{ key: 'userAgent', operator: '=', value: 'Mozilla' }] })
    .addPanel({ title: 'removal', rawSql: countPanel(REMOVAL) })
    .withTimeRange(DASHBOARD_FROM, DASHBOARD_TO)
    .create();

  const { requests, responses } = await captureRequestsAndResponses(context);
  const dashboardPage = await gotoDashboardPage({ uid });
  await closeWhatsNewDialog(page);
  await expect.poll(() => latestPanel(requests, responses, REMOVAL)?.count, { timeout: 30_000 }).toBe(1);
  expect(latestPanel(requests, responses, REMOVAL)?.notices).toEqual([]);

  await clickhouse(`ALTER TABLE ${REMOVAL} DROP COLUMN userAgent`);

  // Within the backend key map's minute the filter still applies; once the map
  // is read again it is left out (3 rows) and the panel warns.
  await expect
    .poll(
      async () => {
        await dashboardPage.refreshDashboard();
        const panel = latestPanel(requests, responses, REMOVAL);
        return panel?.count === 3 && panel.notices.some((n) => warningFor('userAgent').test(n));
      },
      { timeout: BACKEND_KEYS_TTL_MS + 60_000, intervals: [5_000] }
    )
    .toBe(true);
  await expect(page.getByRole('button', { name: warningFor('userAgent') })).toBeVisible({ timeout: 15_000 });
});
