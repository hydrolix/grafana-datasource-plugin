import React, {
  FormEvent,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { QueryEditorProps, SelectableValue } from "@grafana/data";
import { DataSource } from "../datasource";
import {
  EstimateState,
  HdxDataSourceOptions,
  HdxQuery,
  InterpolationContext,
  InterpolationResult,
  QuerySetting,
  QueryType,
  ValidationState,
} from "../types";
import { SQLEditor } from "@grafana/plugin-ui";
import { languageDefinition } from "../editor/languageDefinition";
import {
  Button,
  Icon,
  InlineField,
  InlineLabel,
  Input,
  Monaco,
  Select,
  ToolbarButton,
} from "@grafana/ui";
import {
  deriveInterpolationInterval,
  QUERY_DURATION_REGEX,
} from "../editor/timeRangeUtils";
import { InterpolatedQuery } from "./InterpolatedQuery";
import { toValidationState, ValidationBar } from "./ValidationBar";
import { estimateKey, toEstimateState } from "./scanEstimate";
import { useDebounce } from "react-use";
import { v4 } from "uuid";
import { logError } from "@grafana/runtime";
import {
  ESTIMATE_QUERY_SOURCE,
  SHOW_INTERPOLATED_QUERY_ERRORS,
  VALIDATION_DEBOUNCE_MS,
} from "../constants";

import { css } from "@emotion/css";
import allLabels from "../labels";
import { QuerySettings } from "./QuerySettings";
import { QueryWithAssistantButton, useAssistant } from "@grafana/assistant";
import { AssistantQueryContext } from "../assistant/AssistantQueryContext";
import { ExplainErrorButton } from "../assistant/ExplainErrorButton";

export type Props = QueryEditorProps<
  DataSource,
  HdxQuery,
  HdxDataSourceOptions
>;

export function QueryEditor(props: Props) {
  const labels = allLabels.components.query.editor;
  const alertStyle = css`
    div:has(> div[role="alert"]) {
      min-width: 10rem;
      position: absolute;
      z-index: 1;
    }
  `;
  const onChange = props.onChange;
  const query = props.query;

  const { isAvailable: assistantAvailable } = useAssistant();

  useEffect(() => {
    if (query.format === undefined) {
      onChange({
        ...query,
        format: QueryType.Table,
      });
    }
  }, [onChange, query]);

  const queryTypeOptions = useMemo<Array<SelectableValue<number>>>(
    () =>
      Object.keys(QueryType)
        .filter((key) => Number.isNaN(+key))
        .map((key) => ({
          label: key,
          value: QueryType[key as keyof typeof QueryType],
        })),
    []
  );
  const getQueryTypeValue = useCallback(
    (format: number) => {
      return queryTypeOptions.find((q) => q.value === format);
    },
    [queryTypeOptions]
  );

  const [queryType, setQueryType] = useState(
    getQueryTypeValue(props.query.format ?? QueryType.Table)
  );
  const updateQueryType = useCallback(
    (q: SelectableValue<number>) => {
      setQueryType(() => q);
      props.onChange({ ...props.query, format: q.value });
    },
    [props]
  );

  const [showSql, setShowSql] = useState(false);
  const [interpolationResult, setInterpolationResult] =
    useState<InterpolationResult>({
      originalSql: props.query.rawSql,
      interpolationId: "",
      hasError: false,
    });

  // Only the setter is used: languageDefinition stores the Monaco instance.
  const [, setMonaco] = useState<Monaco | null>(null);

  const onQueryTextChange = (queryText: string) => {
    props.onChange({ ...props.query, rawSql: queryText });
  };
  const onSettingsChange = (settings: QuerySetting[]) => {
    props.onChange({ ...props.query, querySettings: settings });
  };
  let invalidDuration = useRef(false);
  const onRoundChange = (e: FormEvent<HTMLInputElement>) => {
    let round = e.currentTarget.value;

    invalidDuration.current = !QUERY_DURATION_REGEX.test(round);
    props.onChange({ ...props.query, round: round });
  };
  const onRoundBlur = () => {
    if (invalidDuration.current) {
      invalidDuration.current = false;
      props.onChange({ ...props.query, round: "" });
    }
  };

  // track values change and refresh interpolated query
  const [interpolationId, setInterpolationId] = useState<string>("");
  const variablesString = props.datasource.templateSrv
    .getVariables()
    .map((v: any) => (v?.current?.value ? v?.current?.value : v?.filters))
    .map((v: any) => (Array.isArray(v) ? v : [v]))
    .flat()
    .map((v) => (typeof v === "object" ? Object.values(v).join(",") : v))
    .join(":");
  const interpolationIdString = `${props.query.rawSql}|${props.query.round}|${variablesString}`;

  if (interpolationId !== interpolationIdString) {
    setInterpolationId(interpolationIdString);
  }
  // Everything interpolation needs comes from props, so it is available on the
  // first render — no panel run has to have happened first.
  const panelRequest = props.data?.request;
  const interpolationContext = useMemo<InterpolationContext>(
    () => ({
      range: props.range,
      // Not `undefined`: JSON.stringify drops the key, the backend decodes
      // Interval as "" and time.ParseDuration("") fails the whole interpolate
      // or validate request before any macro runs. The interval macros floor
      // at 1, so a zero interval degrades cleanly instead.
      interval: props.range
        ? deriveInterpolationInterval(props.range, panelRequest?.maxDataPoints)
        : "0ms",
      filters: panelRequest?.filters,
      scopedVars: panelRequest?.scopedVars,
    }),
    [props.range, panelRequest]
  );

  useDebounce(
    async () => {
      if (showSql) {
        let interpolatedQuery = await props.datasource.interpolateQuery(
          props.query,
          interpolationId,
          interpolationContext
        );
        setInterpolationResult(interpolatedQuery);
      }
    },
    300,
    [showSql, interpolationId, interpolationContext]
  );
  // eslint-disable-next-line eqeqeq
  let dirty = interpolationResult?.interpolationId != interpolationId;

  // Range and interval are left out: they change on every refresh but rarely
  // affect validity, and each validation hits the cluster.
  const validationKey = `${interpolationIdString}|${JSON.stringify(
    props.query.querySettings ?? []
  )}`;
  const hasSql = !!props.query.rawSql?.trim();
  // A result stored for another key renders as "validating".
  const [validation, setValidation] = useState<{
    key: string;
    state: ValidationState;
  }>();
  const latestValidationKey = useRef(validationKey);
  useEffect(() => {
    latestValidationKey.current = validationKey;
  }, [validationKey]);
  // A stable requestId lets backendSrv cancel superseded validations.
  const validationRequestId = useRef(v4());
  useDebounce(
    async () => {
      if (!hasSql) {
        return;
      }
      const key = validationKey;
      let state: ValidationState;
      try {
        const result = await props.datasource.validateQuery(
          props.query,
          interpolationContext,
          validationRequestId.current
        );
        // Cancelled by a newer validation, which will report instead.
        if (!result) {
          return;
        }
        state = toValidationState(result);
      } catch (e) {
        const error = e instanceof Error ? e : new Error(String(e));
        logError(error, {
          refId: props.query.refId,
          source: "query-validation",
        });
        state = {
          status: "warning",
          message: `${labels.validation.unavailable}: ${error.message}`,
        };
      }
      // A late response must not replace a newer result.
      if (key === latestValidationKey.current) {
        setValidation({ key, state });
      }
    },
    VALIDATION_DEBOUNCE_MS,
    [validationKey]
  );
  let validationState: ValidationState = { status: "idle" };
  if (hasSql) {
    validationState =
      validation?.key === validationKey
        ? validation.state
        : { status: "validating" };
  }

  // Estimates only a valid query or one warned of an unfiltered primary key,
  // keyed by the minute-snapped range.
  const estimateEnabled =
    props.datasource.instanceSettings.jsonData.scanEstimate?.enabled === true;
  const estimateReady =
    estimateEnabled &&
    validation?.key === validationKey &&
    (validation.state.status === "valid" ||
      (validation.state.status === "warning" &&
        validation.state.unfilteredPrimaryKey === true));
  const currentEstimateKey = estimateKey(validationKey, props.range);
  const [estimate, setEstimate] = useState<{
    key: string;
    state: EstimateState;
  }>();
  const latestEstimateKey = useRef(currentEstimateKey);
  useEffect(() => {
    latestEstimateKey.current = currentEstimateKey;
  }, [currentEstimateKey]);
  const estimateRequestId = useRef(v4());
  useDebounce(
    async () => {
      if (!estimateReady) {
        return;
      }
      const key = currentEstimateKey;
      let state: EstimateState;
      try {
        const result = await props.datasource.estimateQuery(
          props.query,
          interpolationContext,
          estimateRequestId.current
        );
        // Cancelled by a newer estimate, which will report instead.
        if (!result) {
          return;
        }
        state = toEstimateState(result);
      } catch (caught) {
        const error =
          caught instanceof Error ? caught : new Error(String(caught));
        logError(error, {
          refId: props.query.refId,
          source: ESTIMATE_QUERY_SOURCE,
        });
        state = { status: "unavailable", reason: error.message };
      }
      if (key === latestEstimateKey.current) {
        setEstimate({ key, state });
      }
    },
    VALIDATION_DEBOUNCE_MS,
    [currentEstimateKey, estimateReady]
  );
  let estimateState: EstimateState = { status: "idle" };
  if (estimateReady) {
    estimateState =
      estimate?.key === currentEstimateKey
        ? estimate.state
        : { status: "estimating" };
  }

  // In a Mixed panel props.queries includes other datasources' queries; keep
  // only ours before the cast. A query without a datasource ref can only
  // belong to this editor's datasource.
  const siblingQueries = (props.queries ?? [props.query]).filter(
    (q) => !q.datasource?.uid || q.datasource.uid === props.datasource.uid
  ) as HdxQuery[];
  return (
    <div>
      {assistantAvailable && (
        <AssistantQueryContext
          datasource={props.datasource}
          rawSql={props.query.rawSql}
          range={props.range}
        />
      )}
      <SQLEditor
        query={props.query.rawSql}
        onChange={onQueryTextChange}
        language={languageDefinition(props, setMonaco)}
      >
        {({ formatQuery }) => {
          return (
            <div>
              <ValidationBar state={validationState} estimate={estimateState} />
              <div
                style={{
                  display: "flex",
                  flexWrap: "wrap",
                  gap: 6,
                  paddingTop: 8,
                }}
              >
                <InlineField
                  data-testid="data-testid query type"
                  label={
                    <InlineLabel width={15} tooltip={labels.queryType.tooltip}>
                      {labels.queryType.label}
                    </InlineLabel>
                  }
                >
                  <Select
                    options={queryTypeOptions}
                    value={queryType}
                    onChange={(v) => updateQueryType(v)}
                    size={"md"}
                  />
                </InlineField>
                <InlineField
                  className={alertStyle}
                  error={"invalid duration"}
                  invalid={invalidDuration.current}
                  label={
                    <InlineLabel width={10} tooltip={labels.round.tooltip}>
                      {labels.round.label}
                    </InlineLabel>
                  }
                >
                  <Input
                    width={10}
                    data-testid="data-testid round input"
                    onChange={onRoundChange}
                    onBlur={onRoundBlur}
                    value={props.query.round}
                  />
                </InlineField>
                {showSql ? (
                  <Button
                    variant={"secondary"}
                    icon="eye-slash"
                    onClick={() => setShowSql(false)}
                  >
                    {labels.hideInterpolatedQuery.label}
                  </Button>
                ) : (
                  <Button
                    variant={"secondary"}
                    icon="eye"
                    onClick={() => setShowSql(true)}
                  >
                    {labels.showInterpolatedQuery.label}
                  </Button>
                )}
                <div
                  style={{
                    marginLeft: "auto",
                    order: 2,
                    display: "flex",
                    gap: 4,
                  }}
                >
                  {/* One gate for both toolbar surfaces: the spec requires the
                      plugin to determine availability before rendering any
                      Assistant UI. QueryWithAssistantButton also self-gates,
                      but relying on that would make the guarantee the SDK's
                      rather than ours. */}
                  {assistantAvailable && (
                    <>
                      <ExplainErrorButton
                        datasource={props.datasource}
                        rawSql={props.query.rawSql}
                        refId={props.query.refId}
                        data={props.data}
                      />
                      <QueryWithAssistantButton<HdxQuery>
                        currentQuery={props.query}
                        queries={siblingQueries}
                        dataSourceInstanceSettings={
                          props.datasource.instanceSettings
                        }
                        datasourceApi={props.datasource}
                        app={props.app}
                      />
                    </>
                  )}
                  <ToolbarButton
                    tooltip={labels.formatQuery.tooltip}
                    onClick={formatQuery}
                  >
                    <Icon name="brackets-curly" />
                  </ToolbarButton>
                  <ToolbarButton
                    tooltip={labels.runQuery.tooltip}
                    onClick={props.onRunQuery}
                  >
                    <Icon name="play" />
                  </ToolbarButton>
                </div>
              </div>
              <QuerySettings
                onSettingsChange={onSettingsChange}
                settings={props.query.querySettings || []}
              ></QuerySettings>
            </div>
          );
        }}
      </SQLEditor>

      <InterpolatedQuery
        sql={interpolationResult.interpolatedSql ?? ""}
        error={interpolationResult.error ?? ""}
        showSQL={showSql}
        dirty={dirty}
        showErrors={SHOW_INTERPOLATED_QUERY_ERRORS}
      />
    </div>
  );
}
