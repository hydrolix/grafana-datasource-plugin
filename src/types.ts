import {
  AdHocVariableFilter,
  DataSourceJsonData,
  ScopedVars,
  TimeRange,
  TypedVariableModel,
} from "@grafana/data";
import { DataQuery } from "@grafana/schema";

export type HdxQuerySource = "annotation";

export interface HdxQuery extends DataQuery {
  rawSql: string;
  round: string;
  queryFormat?: string;
  filters?: AdHocVariableFilter[];
  /**
   * The dashboard's ad hoc table, added per request next to `filters` so the
   * backend can tell a filter skipped by design from one that applies
   * nowhere. Never saved with the dashboard.
   */
  adHocTable?: string;
  format?: number;
  querySettings: QuerySetting[];
  oauthPassThru?: boolean;
  source?: HdxQuerySource;
}

/**
 * QueryType determines the display/query format.
 */
export enum QueryType {
  Table = 1,
  TimeSeries = 0,
  Logs = 2,
}

export const DEFAULT_QUERY: Partial<HdxQuery> = {};

export interface DataPoint {
  Time: number;
  Value: number;
}

export interface DataSourceResponse {
  datapoints: DataPoint[];
}

export interface ScanEstimateOptions {
  enabled?: boolean;
  partitionsCheapBelow?: number;
  partitionsExpensiveAbove?: number;
  gibCheapBelow?: number;
  gibExpensiveAbove?: number;
}

/**
 * These are options configured for each DataSource instance
 */
export interface HdxDataSourceOptions extends DataSourceJsonData {
  scanEstimate?: ScanEstimateOptions;
  /** Opt-in ad-hoc key choices: prefer same-type identity aliases over their physical bases. */
  adHocKeysPreferAliases?: boolean;
  host?: string;
  port?: number;
  useDefaultPort?: boolean;
  credentialsType?: CredentialsType;
  username?: string;
  protocol?: Protocol;
  secure?: boolean;
  path?: string;
  skipTlsVerify?: boolean;
  defaultDatabase?: string;
  defaultRound?: string;
  adHocTimeRangeLookback?: string;
  adHocTableVariable?: string;
  adHocConditionVariable?: string;
  dialTimeout?: string;
  queryTimeout?: string;
  querySettings?: QuerySetting[];
  exposeErrors?: ExposeErrorsOptions;
  oauthPassThru?: boolean;
}

export interface ExposeErrorsOptions {
  enabled?: boolean;
  variableName?: string;
  maxCount?: number;
  ttl?: number;
}

export interface QuerySetting {
  setting: string;
  value: string;
}

interface QuerySettingBase {
  setting: string;
  description: string;
}

interface NumberQuerySetting extends QuerySettingBase {
  type: "number";
  default: number;
  min?: number;
}

interface BooleanQuerySetting extends QuerySettingBase {
  type: "boolean";
  default: boolean;
}

interface TextQuerySetting extends QuerySettingBase {
  type: "text" | "textarea";
  default?: string;
}

interface DurationQuerySetting extends QuerySettingBase {
  type: "duration";
  default?: string;
}

/**
 * A query setting this plugin knows, as listed in `labels.ts`
 * (`components.querySettings.values`).
 */
export type QuerySettingDefinition =
  | NumberQuerySetting
  | BooleanQuerySetting
  | TextQuerySetting
  | DurationQuerySetting;

/**
 * Value that is used in the backend, but never sent over HTTP to the frontend
 */
export interface HdxSecureJsonData {
  password?: string;
  token?: string;
}

export enum Protocol {
  Native = "native",
  Http = "http",
}

export enum CredentialsType {
  UserAccount = "userAccount",
  ServiceAccount = "serviceAccount",
  ForwardOAuth = "forwardOAuth",
  /**
   * Forward the signed-in user's OAuth token, but exchange it for a cluster
   * token before querying. For a Grafana whose users sign in through an issuer
   * the cluster does not accept directly — a Hydrolix Console realm, say —
   * where forwarding the token unchanged is refused on its audience.
   *
   * The exchange endpoint and its per-cluster credentials come from Grafana's
   * server configuration, so this mode stores no secret on the datasource.
   */
  ForwardOAuthExchange = "forwardOAuthExchange",
}

export interface AdHocFilterKeys {
  text: string;
  value?: string | number;
  group?: string;
  type: string;
  /**
   * The physical column this key is a same-type identity alias of
   * (`client_ip String ALIAS cliIP` → `"cliIP"`). Unset for physical columns
   * and for computed, type-changing, unresolved or chained aliases.
   */
  aliasFor?: string;
}

export interface MacroCTEResponse extends ResourceResponse<MacroCTE[]> {}
export interface InterpolationResponse extends ResourceResponse<string> {}

export interface ResourceResponse<T> {
  originalSql: string;
  error: boolean;
  errorMessage: string;
  data: T;
}

/**
 * Render-time context the interpolation resource needs, supplied by whoever
 * asks for interpolation rather than read back off the datasource instance.
 * `interval` is a duration string the Go backend can parse.
 */
export interface InterpolationContext {
  range?: TimeRange;
  interval?: string;
  filters?: AdHocVariableFilter[];
  scopedVars?: ScopedVars;
}

export interface InterpolationResult {
  originalSql: string;
  interpolationId: string;
  interpolatedSql?: string;
  finalSql?: string;
  hasError: boolean;
  error?: string;
}

/** The `data` of a /validate resource response. */
export interface ValidationResult {
  error?: string;
  warning?: string;
  /** Not a single SELECT, so not dry-run. */
  skipped?: boolean;
  /** The warning is that a primary key is not filtered. */
  unfilteredPrimaryKey?: boolean;
}

export type ValidationState =
  | { status: "idle" }
  | { status: "validating" }
  | { status: "valid" }
  | { status: "error"; message: string }
  | { status: "warning"; message: string; unfilteredPrimaryKey?: boolean };

export type CostTier = "cheap" | "risky" | "expensive";

export interface EstimateResult {
  skipped?: boolean;
  unavailable?: string;
  rows: number;
  partitions: number;
  bytes: number;
  wholeTable?: boolean;
  tier?: CostTier;
  /** hdx_query_max_partitions; set only when partitions exceeds it. */
  maxPartitions?: number;
}

export type EstimateState =
  | { status: "idle" }
  | { status: "estimating" }
  | { status: "unavailable"; reason: string }
  | { status: "ready"; result: EstimateResult };

export interface SelectQuery {
  SelectItems: SelectItem[];
  From: Expr;
  Where: Expr;
  GroupBy: GroupBy;
  OrderBy: OrderBy;
  Settings: Settings;
}

export interface Settings {
  Items: Expr[];
}
export interface SelectItem {
  Expr: Expr;
  Modifiers: [];
  Alias: Alias;
}
interface OrderBy {
  Items: Expr[];
}
interface GroupBy {
  AggregateType: string;
  Expr: Expr;
}
export interface Alias {
  Name: string;
}
export interface ColumnExprList {
  HasDistinct: boolean;
  Items: Expr[];
}
export interface Params {
  Items: ColumnExprList;
}
export interface TableIdentifier {}

export interface Expr {
  Expr: Expr;
  Name: string;
  Literal: string;
  Alias: Alias;
  Direction: string;
  Params: Params;
  LeftExpr: Expr;
  RightExpr: Expr;
  Table: Expr;
  Database: Expr;
  Operation: string;
}

export interface MacroFunctionMap {
  [macro: string]: (
    params: string[],
    context: Context,
    index: number
  ) => string;
}

export interface Context {
  templateVars: TypedVariableModel[];
  query: string;
}

export interface MacroCTE {
  macro: string;
  macroPos: number;
  cte: string;
}

export interface ErrorFixSuggestion {
  time: string;
  message: string;
  template?: string;
  groups?: { [name: string]: string };
}

export interface ErrorTemplate {
  code: number;
  name: string;
  regexp: string;
  template: string;
}
