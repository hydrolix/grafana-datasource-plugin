import {
  AdHocVariableFilter,
  ConstantVariableModel,
  CoreApp,
  DataFrame,
  dateTime,
  DataQueryError,
  DataQueryRequest,
  DataQueryResponse,
  DataSourceGetTagKeysOptions,
  DataSourceGetTagValuesOptions,
  DataSourceInstanceSettings,
  Field,
  getTimeZone,
  getTimeZoneInfo,
  MetricFindValue,
  ScopedVars,
  TestDataSourceResponse,
  TimeRange,
} from "@grafana/data";
import {
  DataSourceWithBackend,
  getTemplateSrv,
  isFetchError,
  logError,
  logWarning,
  TemplateSrv,
} from "@grafana/runtime";
import {
  MacroCTEResponse,
  Context,
  DEFAULT_QUERY,
  HdxDataSourceOptions,
  HdxQuery,
  InterpolationContext,
  InterpolationResult,
  TableIdentifier,
  InterpolationResponse,
  QuerySetting,
  ValidationResult,
  EstimateResult,
} from "./types";
import { from, Observable, switchMap } from "rxjs";
import { map } from "rxjs/operators";
import { ErrorMessageBeautifier } from "./errors/errorBeautifier";
import { getMetadataProvider } from "./editor/metadataProvider";
import { preferIdentityAliases } from "./editor/preferIdentityAliases";
import { parseLookbackSeconds } from "./editor/timeRangeUtils";
import { getColumnKeysForMapStatement, getColumnValuesStatement } from "./ast";
import {
  AD_HOC_PRELOAD_LOOKBACK_SECONDS,
  MAP_KEY_REGEX,
  NULLABLE_MAP_TYPES,
  NULLABLE_TYPES,
  SYNTHETIC_EMPTY,
  SYNTHETIC_NULL,
  VALIDATION_QUERY_SOURCE,
  ESTIMATE_QUERY_SOURCE,
} from "./constants";
import { replace } from "./syntheticVariables";
import { applyConditionalAll } from "./macros/macrosApplier";
import { ErrorExposer } from "./errors/errorExposer";
import { resolveExposeErrors } from "./defaultConfigs";
import {
  getDefaultQuery,
  isAnnotationRequest,
  prepareQuery,
} from "./annotations";

// backendSrv rejects a cancelled request with `{cancelled: true}`, no Error.
const isCancelledRequest = (e: unknown): boolean =>
  typeof e === "object" &&
  e !== null &&
  (e as { cancelled?: unknown }).cancelled === true;

const requestErrorMessage = (e: unknown): string => {
  if (isFetchError(e)) {
    const message = e.data?.message;
    return typeof message === "string" && message
      ? message
      : e.statusText || `HTTP ${e.status}`;
  }
  return e instanceof Error ? e.message : String(e);
};

const unquoteIdentifier = (s: string): string => {
  const t = s.trim();
  return /^([`"]).*\1$/.test(t) ? t.slice(1, -1) : t;
};

// Splits `db.table` on the first dot outside identifier quotes and returns
// the bare names: akamai.`logs#redacted` is ["akamai", "logs#redacted"].
const QUALIFIED_NAME = /^((?:`[^`]*`|"[^"]*"|[^.`"])*)\.(.*)$/s;

export const splitTableName = (s: string): string[] => {
  const match = QUALIFIED_NAME.exec(s);
  return (match ? [match[1], match[2]] : [s]).map(unquoteIdentifier);
};

const PLAIN_IDENTIFIER = /^[A-Za-z_][A-Za-z0-9_]*$/;

// Backticks a bare name unless it is a plain identifier; a name containing a
// backtick is rejected, as the backend's quoteIdentifier does.
const quoteIdentifier = (s: string): string | undefined =>
  PLAIN_IDENTIFIER.test(s) ? s : s.includes("`") ? undefined : `\`${s}\``;

// Rebuilds the ad hoc table variable as `db.table`, defaulting the database
// and quoting each part, so an unquoted view name (akamai.logs#redacted)
// reaches DESCRIBE as akamai.`logs#redacted`.
export const qualifiedTableName = (
  s: string,
  defaultDatabase?: string
): string | undefined => {
  const parts = splitTableName(s);
  const [schema, table] =
    parts.length === 2 ? parts : [defaultDatabase ?? "", parts[0]];
  const quotedSchema = quoteIdentifier(schema);
  const quotedTable = quoteIdentifier(table);
  return quotedSchema && quotedTable
    ? `${quotedSchema}.${quotedTable}`
    : undefined;
};

export class DataSource extends DataSourceWithBackend<
  HdxQuery,
  HdxDataSourceOptions
> {
  public readonly metadataProvider = getMetadataProvider(this);
  private readonly beautifier = new ErrorMessageBeautifier();
  private errorExposer!: ErrorExposer;

  constructor(
    public instanceSettings: DataSourceInstanceSettings<HdxDataSourceOptions>,
    readonly templateSrv: TemplateSrv = getTemplateSrv()
  ) {
    super(instanceSettings);
    this.errorExposer = new ErrorExposer(
      this.beautifier,
      this.templateSrv,
      resolveExposeErrors(this.instanceSettings.jsonData?.exposeErrors)
    );
    this.annotations = { prepareQuery, getDefaultQuery };
  }

  async metricFindQuery(query: Partial<HdxQuery> | string, options?: any) {
    const hdxQuery: Partial<HdxQuery> =
      typeof query === "string" ? { rawSql: query } : query;
    if (!hdxQuery.rawSql) {
      return [];
    }
    const frame = await this.runQuery(hdxQuery, options);
    if (frame.fields?.length === 0) {
      return [];
    }
    if (frame?.fields?.length === 1) {
      return frame?.fields[0]?.values.map((text) => ({ text, value: text }));
    }
    // convention - assume the first field is an id field
    const ids = frame?.fields[0]?.values;
    return frame?.fields[1]?.values.map((text, i) => ({ text, value: ids[i] }));
  }

  query(request: DataQueryRequest<HdxQuery>): Observable<DataQueryResponse> {
    if (isAnnotationRequest(request)) {
      request = { ...request, app: "annotation" };
    }
    let targets$ = from(
      Promise.all(
        request.targets.map(async (t) => await this.prepareTarget(t, request))
      )
    );
    return targets$.pipe(
      switchMap((targets) =>
        super
          .query({
            ...request,
            targets,
          })
          .pipe(
            map((response: DataQueryResponse) => {
              const errors = response.errors?.map((error: DataQueryError) => {
                logError(
                  {
                    name: `DataQueryError with status ${error.statusText}`,
                    message: error.message || "",
                  },
                  {
                    data_message: error.data?.message || "",
                    data_error: error.data?.error || "",
                    message: error.message || "",
                    status: error.status?.toString() || "",
                    statusText: error.statusText || "",
                    refId: error.refId || "",
                    traceId: error.traceId || "",
                    type: "" + error.type,
                  }
                );
                if (error.message) {
                  this.errorExposer.addErrorToVariable(error.message);

                  let message = this.beautifier.beautify(error.message);
                  if (message) {
                    return { ...error, message: message };
                  }
                }

                return error;
              });

              return {
                ...response,
                errors: errors,
                error: undefined,
              };
            })
          )
      )
    );
  }

  private async prepareTarget(
    t: HdxQuery,
    request: DataQueryRequest<HdxQuery>
  ) {
    return {
      ...t,
      querySettings: this.resolveQuerySettings(t, {
        raw_query: () => t.rawSql,
        query_source: () => request.app,
        "panel.id": () =>
          request.panelId !== undefined ? String(request.panelId) : "",
        "panel.name": () => request.panelName ?? "",
        app: () => request.app,
        ref_id: () => t.refId,
      }),
      meta: {
        timezone: this.resolveTimezone(request),
      },
    };
  }

  private resolveQuerySettings(
    t: HdxQuery,
    vars: { [v: string]: () => string }
  ): QuerySetting[] {
    const builder = this.querySettingsBuilder(vars);
    builder.addSettings(this.instanceSettings.jsonData.querySettings ?? []);
    builder.addSettings(t.querySettings ?? []);
    return builder.build();
  }

  private querySettingsBuilder(vars: { [v: string]: () => string }) {
    const accumulator: { [v: string]: string } = {};
    return {
      addSettings: (querySettings: QuerySetting[]) =>
        // Anything that is not an array has no entries to merge.
        Array.isArray(querySettings) &&
        querySettings
          .filter((s) => s?.setting)
          .reduce((acc: { [key: string]: any }, s) => {
            acc[s.setting] = replace(
              // A missing value is an empty one, which the backend leaves out.
              this.templateSrv.replace(`${s.value ?? ""}`),
              vars
            );
            return acc;
          }, accumulator),
      build: (): QuerySetting[] =>
        Object.keys(accumulator).map((s) => ({
          setting: s,
          value: accumulator[s],
        })),
    };
  }

  public async interpolateQuery(
    query: HdxQuery,
    interpolationId: string,
    context: InterpolationContext
  ): Promise<InterpolationResult> {
    const sql = this.prepareSql(query.rawSql, context.scopedVars);

    let result: InterpolationResult = {
      originalSql: query.rawSql,
      interpolationId,
      interpolatedSql: sql,
      finalSql: sql,
      hasError: false,
    };
    try {
      let interpolationResponse = await this.getInterpolatedQuery(
        {
          ...query,
          rawSql: sql,
        },
        context
      );
      if (interpolationResponse.error) {
        result = {
          ...result,
          hasError: true,
          error: interpolationResponse.errorMessage,
        };
      } else {
        result = {
          ...result,
          interpolatedSql: interpolationResponse.data,
        };
      }
    } catch (e: any) {
      console.error(e);
      result = {
        ...result,
        hasError: true,
        error: "Unknown ast parsing error",
      };
    }
    return result;
  }

  // Mirrors applyTemplateVariables: template variables (incl. the panel's
  // scopedVars) and $__conditionalAll; other macros expand server-side.
  private prepareSql(rawSql: string, scopedVars?: ScopedVars): string {
    const macroContext: Context = {
      templateVars: this.templateSrv.getVariables(),
      query: rawSql,
    };
    return this.templateSrv.replace(
      applyConditionalAll(rawSql, macroContext),
      scopedVars
    );
  }

  /** Request body shared by the validate and estimate resources. */
  private analysisRequestBody(
    query: HdxQuery,
    context: InterpolationContext,
    querySource: string
  ) {
    return {
      data: {
        rawSql: this.prepareSql(query.rawSql, context.scopedVars),
        range: context.range,
        interval: context.interval,
        filters: context.filters,
        round: query.round,
        querySettings: this.resolveQuerySettings(query, {
          raw_query: () => query.rawSql,
          query_source: () => querySource,
          "panel.id": () => "",
          "panel.name": () => "",
          app: () => querySource,
          ref_id: () => query.refId,
        }),
      },
    };
  }

  /** Resolves to undefined when cancelled by a newer call. */
  private async postAnalysis<Result>(
    resource: string,
    query: HdxQuery,
    context: InterpolationContext,
    requestId: string,
    querySource: string,
    failureMessage: string
  ): Promise<Result | undefined> {
    let response: {
      error: boolean;
      errorMessage?: string;
      data?: Result;
    };
    try {
      response = await this.postResource(
        resource,
        this.analysisRequestBody(query, context, querySource),
        // The bar shows failures; a toast would fire on every editing pause.
        { requestId, showErrorAlert: false }
      );
    } catch (e) {
      if (isCancelledRequest(e)) {
        return undefined;
      }
      throw new Error(requestErrorMessage(e));
    }
    if (response.error || !response.data) {
      throw new Error(response.errorMessage || failureMessage);
    }
    return response.data;
  }

  /** Resolves to undefined when cancelled by a newer call. */
  async validateQuery(
    query: HdxQuery,
    context: InterpolationContext,
    requestId: string
  ): Promise<ValidationResult | undefined> {
    const result = await this.postAnalysis<ValidationResult>(
      "validate",
      query,
      context,
      requestId,
      VALIDATION_QUERY_SOURCE,
      "Query validation failed"
    );
    if (!result) {
      return undefined;
    }
    const { error } = result;
    return error
      ? { ...result, error: this.beautifier.beautify(error) ?? error }
      : result;
  }

  /** Resolves to undefined when cancelled by a newer call. */
  estimateQuery(
    query: HdxQuery,
    context: InterpolationContext,
    requestId: string
  ): Promise<EstimateResult | undefined> {
    return this.postAnalysis<EstimateResult>(
      "estimate",
      query,
      context,
      requestId,
      ESTIMATE_QUERY_SOURCE,
      "Scan estimate failed"
    );
  }

  wrapSyntaxError(errorMessage: string, query: string) {
    if (!errorMessage || errorMessage === "Unknown Error") {
      return `Cannot apply ad hoc filter: unknown error occurred while parsing query '${query}'`;
    }
    const fullMessage = errorMessage;
    const errorRegExp = /^line\s(\d*):(\d*) (.*)$/;

    const [message] = fullMessage.split("\n");
    const match = errorRegExp.exec(message);
    if (match) {
      return `Cannot apply Grafana macros due to a query syntax error at line ${
        +match[1] + 1
      }: ${match[3]}\nPlease correct the query syntax.`;
    } else {
      return fullMessage;
    }
  }

  getDefaultQuery(_: CoreApp): Partial<HdxQuery> {
    return DEFAULT_QUERY;
  }

  applyTemplateVariables(
    query: HdxQuery,
    scoped: ScopedVars,
    filters: AdHocVariableFilter[] = []
  ): HdxQuery {
    let rawQuery = query.rawSql || "";
    rawQuery = applyConditionalAll(rawQuery, {
      query: rawQuery,
      templateVars: this.templateSrv.getVariables(),
    });
    return {
      ...query,
      filters,
      rawSql: this.replace(rawQuery, scoped) || "",
    };
  }

  /**
   * Ad-hoc filter keys for the ad-hoc table. With `adHocKeysPreferAliases` on,
   * the only difference from stock is the `preferIdentityAliases` pass over
   * the memoized key list before the Map-key enumeration: no extra DESCRIBE,
   * Map columns still expand, and `getTagValues` still resolves a hidden
   * base because it reads the unfiltered list.
   */
  async getTagKeys(
    options?: DataSourceGetTagKeysOptions<HdxQuery>
  ): Promise<MetricFindValue[]> {
    let table = this.adHocFilterTableName();

    if (table) {
      // The primary key is resolved once here rather than per Map column:
      // N Map columns would otherwise race N identical lookups against the
      // memo before the first one lands.
      const [tableKeys, timeColumn] = await Promise.all([
        this.metadataProvider.tableKeys(table),
        this.resolvePreloadTimeColumn(table),
      ]);
      const keys = this.instanceSettings.jsonData.adHocKeysPreferAliases
        ? preferIdentityAliases(tableKeys)
        : tableKeys;
      const maps = await Promise.all(
        keys
          .filter((key) => key.type.includes("Map"))
          .map((key) => key.value?.toString())
          .filter((key): key is string => !!key)
          .map((column) =>
            this.getTagKeysForMap(
              column,
              table,
              timeColumn,
              options?.timeRange,
              options?.filters
            )
          )
      ).then((response: Array<{ key: string; val: string[] }>) =>
        response.reduce((map, obj) => {
          map[obj.key] = obj.val;
          return map;
        }, {} as { [key: string]: string[] })
      );

      return keys
        .map((key) => {
          return (key.value || "") in maps
            ? maps[key.value!].map((r: string) => ({
                ...key,
                value: r,
                text: r,
              }))
            : key;
        })
        .flat();
    } else {
      return [];
    }
  }

  /**
   * `timeColumn` is the table's resolved primary key. Only `""` selects the
   * keyless statement, which carries no time macro and therefore gets no
   * range (see `adHocPreloadRange`). `undefined` — the frontend lookup
   * failed — keeps the keyed statement: its `$__timeFilter()` is resolved by
   * the backend from its own lookup, exactly as before the keyless form
   * existed, so a transient frontend failure never changes what is scanned.
   */
  async getTagKeysForMap(
    column: string,
    table: string,
    timeColumn: string | undefined,
    timeRange?: TimeRange,
    filters?: AdHocVariableFilter[]
  ): Promise<{ key: string; val: string[] }> {
    const response = await this.metadataProvider.executeQuery(
      getColumnKeysForMapStatement(
        column,
        table,
        timeColumn,
        this.adHocLookbackSeconds()
      ),
      timeColumn === "" ? undefined : this.adHocPreloadRange(timeRange),
      filters
    );
    let values: string[] = this.getValuesFromResponse(response);
    return { key: column, val: values.map((v) => `${column}['${v}']`) };
  }

  async getInterpolatedQuery(
    query: HdxQuery,
    context: InterpolationContext
  ): Promise<InterpolationResponse> {
    return this.postResource("interpolate", {
      data: {
        rawSql: query.rawSql,
        range: context.range,
        interval: context.interval,
        filters: context.filters,
        round: query.round,
      },
    }).then((a: any) => ({
      error: a.error,
      errorMessage: a.errorMessage,
      data: a.data as string,
      originalSql: query.rawSql,
    }));
  }

  // Read by the Assistant's QueryWithAssistantButton to phrase its prompt
  // around the current query instead of asking for a brand-new one.
  getQueryDisplayText(query: HdxQuery): string {
    return query.rawSql || "";
  }

  // Parses SQL via the backend /ast resource (clickhouse-sql-parser). The
  // parse itself runs no query, but sqlds connects to the cluster when it
  // creates the datasource instance — before serving its first resource call
  // — so an unreachable cluster fails this too. Also rejects on syntax
  // errors, normal for mid-edit SQL; callers treat either as "no structure
  // available".
  async getAst(sql: string): Promise<unknown> {
    const response: { error?: boolean; errorMessage?: string; data?: unknown } =
      await this.postResource("ast", { data: { query: sql } });
    if (response.error) {
      throw new Error(response.errorMessage || "Unknown ast parsing error");
    }
    return response.data;
  }

  async getMacroCTE(query: string): Promise<MacroCTEResponse> {
    if (query.toUpperCase().startsWith("DESCRIBE")) {
      return {
        error: false,
        errorMessage: "",
        data: [],
        originalSql: query,
      };
    }
    return this.postResource("macroCTE", {
      data: { query },
    }).then((a: any) => ({
      error: a.error,
      errorMessage: a.errorMessage,
      data: a.data,
      originalSql: query,
    }));
  }

  async getTagValues(
    options: DataSourceGetTagValuesOptions
  ): Promise<MetricFindValue[]> {
    let table = this.adHocFilterTableName();
    if (!table) {
      return [];
    }

    const [keys, timeColumn] = await Promise.all([
      this.metadataProvider.tableKeys(table),
      this.resolvePreloadTimeColumn(table),
    ]);
    const isMapKey = MAP_KEY_REGEX.test(options.key);

    const keyNames = keys.map((k) => k.value);

    if (
      (!isMapKey && !keyNames.includes(options.key)) ||
      (isMapKey &&
        !keyNames
          .filter((name) => !!name)
          .map((name) => name!.toString())
          .some((name) => options.key.startsWith(name)))
    ) {
      logWarning(
        `ad hoc filter key ${options.key} is not available for table ${table}`
      );
      return [];
    }
    const type = keys.find((k) => k.value === options.key)?.type;
    let column: string;
    if (type?.includes("Array")) {
      column = `arrayJoin(${options.key})`;
    } else {
      column = options.key;
    }

    // For map-access keys (e.g. attrs['env']) the key list only carries the
    // base map column, never the full accessor - resolve the base column's
    // type and gate on the nullable Map(String, Nullable(...)) variant.
    const nullGateType = isMapKey
      ? keys.find((k) => k.value === options.key.split("['")[0])?.type
      : type;
    const nullableTypes = isMapKey ? NULLABLE_MAP_TYPES : NULLABLE_TYPES;
    const isNullable = !!nullGateType && nullableTypes.includes(nullGateType);

    if (timeColumn === undefined) {
      return [];
    }

    const sql = getColumnValuesStatement(
      column,
      table,
      timeColumn,
      this.getAdHocFilterValueCondition(),
      this.adHocLookbackSeconds()
    );
    let response = await this.metadataProvider.executeQuery(
      sql,
      timeColumn ? this.adHocPreloadRange(options.timeRange) : undefined,
      options.filters
    );
    let values: string[] = this.getValuesFromResponse(response);
    return [
      // Not a truthiness check: numeric columns arrive as numbers, and 0 is a
      // real value. Raw NULLs are dropped here; "" becomes SYNTHETIC_EMPTY.
      // NaN is dropped: picking it renders `col = 'NaN'`, which never matches
      // because NaN != NaN. Number.isNaN, not isNaN: isNaN coerces strings.
      ...values
        .filter(
          (v) =>
            v !== null && v !== undefined && v !== "" && !Number.isNaN(v)
        )
        .filter((v) => ![SYNTHETIC_EMPTY, SYNTHETIC_NULL].includes(v)),

      values.filter((v) => v === "").length ? SYNTHETIC_EMPTY : null,
      isNullable ? SYNTHETIC_NULL : null,
    ]
      .filter((v) => v !== null)
      .map((n: string) => ({
        text: n,
        value: n,
      }));
  }
  /**
   * The preload time column for `table`: its primary key, `""` when the table
   * declares none, `undefined` when the lookup failed or found no such table.
   * Only `""` may select the keyless statement — a transient failure on a
   * keyed table must not turn into an unfiltered scan on every dropdown open.
   * For `undefined`, callers keep the pre-keyless behavior: `getTagValues`
   * skips the preload, `getTagKeysForMap` sends the backend-resolved keyed
   * statement.
   */
  private async resolvePreloadTimeColumn(
    table: string
  ): Promise<string | undefined> {
    try {
      return await this.metadataProvider.primaryKey(
        this.getTableIdentifier(table)
      );
    } catch (e) {
      logWarning(
        `ad hoc filter preload skipped: cannot resolve the primary key of ${table}: ${e}`
      );
      return undefined;
    }
  }

  private getValuesFromResponse(response: DataQueryResponse): string[] {
    let fields: Field[] = response.data[0]?.fields?.length
      ? response.data[0].fields
      : [];
    return fields[0]?.values || [];
  }

  /**
   * Time window for the ad-hoc key/value preload queries. Resolution order is
   * tag-keys options -> template service -> trailing lookback.
   *
   * Only called for the time-filtered statements. `ZERO_TIME_RANGE` — the
   * sentinel `executeQuery` substitutes for a missing range — means "this
   * metadata query has no time macro", so letting it reach a filtered query
   * resolves to a 1970 window that returns no rows and silently erases the
   * column from the ad-hoc dropdown. This never returns undefined, so the
   * sentinel cannot arrive that way.
   *
   * The keyless form reaches the sentinel by design, by skipping this method
   * entirely: its SQL carries no time macro, which is exactly the contract
   * `ZERO_TIME_RANGE` documents for the `system.*` / `DESCRIBE` lookups.
   * There is no window to cap or round when nothing filters on time.
   */
  private adHocPreloadRange(timeRange?: TimeRange): TimeRange {
    const resolved = timeRange ?? this.templateServiceRange();
    if (resolved) {
      return this.capPreloadTimeRange(resolved);
    }
    // Last resort: the same configured lookback the cap enforces for long
    // ranges.
    const to = dateTime();
    const from = dateTime(to.valueOf() - this.adHocLookbackSeconds() * 1000);
    return { from, to, raw: { from, to } };
  }

  /**
   * Fallback for a `getTagKeys` / `getTagValues` call whose options arrive
   * without a populated `timeRange`.
   *
   * Now defensive rather than load-bearing. It was load-bearing on Grafana
   * 10.4, which left the field unset even though it has existed on
   * `DataSourceFilteringRequestOptions` since 10.3; every version at or above
   * the current `>=11.0.0` floor populates it. Kept because the cost is one
   * property read and the failure it prevents is silent rather than loud: an
   * unresolved range falls through to a relative window, the metadata query
   * finds no rows, and the column simply disappears from the dropdown with no
   * error surfaced. That is exactly how it failed on 10.4.18, caught only by
   * `tests/adHocMapKeys.spec.ts`.
   *
   * `timeRange` is absent from the published `TemplateSrv` type — `runQuery`
   * reads it the same way — so the value carries no type guarantee. Shape-guard
   * it rather than letting a reshaped value throw out of
   * `capPreloadTimeRange` and reject the whole `getTagKeys` promise.
   */
  private templateServiceRange(): TimeRange | undefined {
    const range = (this.templateSrv as any).timeRange;
    return Number.isFinite(range?.from?.valueOf?.()) &&
      Number.isFinite(range?.to?.valueOf?.())
      ? (range as TimeRange)
      : undefined;
  }

  /**
   * Ad-hoc preload lookback in seconds: the datasource's
   * `adHocTimeRangeLookback`, or the 24h default when unset or invalid. Bounds
   * the fallback window, the cap on resolved ranges, and the
   * `hdx_query_max_timerange_sec` guardrail alike.
   */
  private adHocLookbackSeconds(): number {
    return (
      parseLookbackSeconds(
        this.instanceSettings.jsonData.adHocTimeRangeLookback
      ) ?? AD_HOC_PRELOAD_LOOKBACK_SECONDS
    );
  }

  private capPreloadTimeRange(range: TimeRange): TimeRange {
    const lookbackFromMs =
      range.to.valueOf() - this.adHocLookbackSeconds() * 1000;
    if (range.from.valueOf() >= lookbackFromMs) {
      // Already inside the lookback, so nothing to cap. Return the range
      // untouched rather than rebuilding it: the rewrite below would freeze a
      // relative `raw` (e.g. "now-6h") to an absolute instant for no gain.
      return range;
    }
    // `raw` describes the same window in unresolved form, so it has to move
    // with `from` — a capped window is no longer whatever the picker said
    // (e.g. "now-90d"). `to` is untouched, so `raw.to` carries through.
    return {
      ...range,
      from: dateTime(lookbackFromMs),
      raw: {
        ...range.raw,
        from: dateTime(lookbackFromMs),
      },
    };
  }

  private adHocFilterTableName() {
    let table = this.replace(
      `$\{${this.instanceSettings.jsonData.adHocTableVariable}}`
    )?.trim();

    if (table && !table.startsWith("${")) {
      return qualifiedTableName(
        table,
        this.instanceSettings.jsonData.defaultDatabase
      );
    } else {
      return undefined;
    }
  }

  private getAdHocFilterValueCondition(): string {
    const varName = this.instanceSettings.jsonData.adHocConditionVariable;
    if (!varName) {
      return "";
    }
    const variable = this.templateSrv
      .getVariables()
      .find((v) => v.name === varName);
    if (!variable) {
      return "";
    }
    return (variable as ConstantVariableModel).query;
  }

  private getTableIdentifier(s: string): TableIdentifier {
    const [schema, table] = splitTableName(s);
    return { schema, table };
  }

  filterQuery(query: HdxQuery): boolean {
    // if no query has been provided, prevent the query from being executed
    return !!query.rawSql;
  }

  private runQuery(
    request: Partial<HdxQuery>,
    options?: any
  ): Promise<DataFrame> {
    return new Promise((resolve) => {
      const req = {
        targets: [{ ...request, refId: String(Math.random()) }],
        range: options ? options.range : (this.templateSrv as any).timeRange,
      } as DataQueryRequest<HdxQuery>;
      this.query(req).subscribe((res: DataQueryResponse) => {
        resolve(res.data[0] || { fields: [] });
      });
    });
  }

  private replace(value?: string, scopedVars?: ScopedVars) {
    if (value !== undefined) {
      return this.templateSrv.replace(value, scopedVars);
    }
    return value;
  }

  private resolveTimezone(
    request: DataQueryRequest<HdxQuery>
  ): string | undefined {
    // timezone specified in the time picker
    if (request.timezone && request.timezone !== "browser") {
      return request.timezone;
    }
    // fall back to the local timezone
    const localTimezoneInfo = getTimeZoneInfo(getTimeZone(), Date.now());
    return localTimezoneInfo?.ianaName;
  }

  testDatasource(): Promise<TestDataSourceResponse> {
    return super.testDatasource().catch((error) => {
      if (error.message) {
        const message = this.beautifier.beautify(error.message);
        if (message) {
          return { ...error, message: message };
        }
      }
      return error;
    });
  }
}
