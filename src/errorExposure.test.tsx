import React from "react";
import { firstValueFrom, of } from "rxjs";
import { fireEvent, render, screen } from "@testing-library/react";
import { DataQueryRequest } from "@grafana/data";
import { locationService } from "@grafana/runtime";
import {
  MockDataSourceInstanceSettings,
  setupDataSourceMock,
} from "__mocks__/datasource";
import { initialCustomVariableModelState } from "__mocks__/variable";
import { ConfigEditor, Props } from "components/ConfigEditor";
import allLabels from "labels";
import { ExposeErrorsOptions, HdxDataSourceOptions, HdxQuery } from "types";

const labels = allLabels.components.config.editor;

const BASE_JSON_DATA: HdxDataSourceOptions = {
  ...MockDataSourceInstanceSettings.jsonData,
  host: "https://domain.com",
  port: 433,
  useDefaultPort: false,
  username: "use",
};

// Stored jsonData is untyped: provisioning and the HTTP API can store any
// JSON value under exposeErrors.
type Stored = Record<string, unknown> | null | undefined;

const cases: Array<{ name: string; stored: Stored; records: boolean }> = [
  { name: "no block", stored: undefined, records: true },
  { name: "a null block", stored: null, records: true },
  { name: "an empty block", stored: {}, records: true },
  { name: "a block without enabled", stored: { variableName: "errs" }, records: true },
  {
    name: "null keys",
    stored: { enabled: null, variableName: null, maxCount: null, ttl: null },
    records: true,
  },
  {
    name: "a custom block",
    stored: { enabled: true, variableName: "my_errs", maxCount: 2, ttl: 60 },
    records: true,
  },
  { name: "quoted numbers", stored: { maxCount: "5", ttl: "300" }, records: true },
  { name: "a disabled block", stored: { enabled: false }, records: false },
  { name: "an empty variable name", stored: { variableName: "" }, records: false },
  { name: "a blank variable name", stored: { variableName: "  " }, records: false },
  { name: "a zero max count", stored: { maxCount: 0 }, records: false },
  { name: "a negative max count", stored: { maxCount: -1 }, records: false },
  { name: "a non-numeric max count", stored: { maxCount: "abc" }, records: false },
  { name: "a zero TTL", stored: { ttl: 0 }, records: false },
  { name: "a negative TTL", stored: { ttl: -5 }, records: false },
];

function jsonDataWith(stored: Stored): HdxDataSourceOptions {
  return stored === undefined
    ? BASE_JSON_DATA
    : { ...BASE_JSON_DATA, exposeErrors: stored as ExposeErrorsOptions };
}

function renderEditor(jsonData: HdxDataSourceOptions) {
  render(
    <ConfigEditor
      options={
        {
          jsonData,
          secureJsonData: {},
          secureJsonFields: {},
        } as unknown as Props["options"]
      }
      onOptionsChange={jest.fn()}
    />
  );
  fireEvent.click(
    screen.getByLabelText(`Expand section ${labels.additionalSettings.label}`)
  );
  const switchOn = screen
    .getByTestId(labels.exposeErrorsEnabled.testId)
    .querySelector("input")!.checked;
  const fieldMarked = [
    labels.exposeErrorsVariableName.error,
    labels.exposeErrorsMaxCount.error,
    labels.exposeErrorsTtl.error,
  ].some((error) => screen.queryByText(error) !== null);
  return {
    recording: switchOn && !fieldMarked,
    variableName: switchOn
      ? (
          screen.getByLabelText(
            labels.exposeErrorsVariableName.label
          ) as HTMLInputElement
        ).value
      : undefined,
  };
}

async function reportQueryError(jsonData: HdxDataSourceOptions) {
  const configuredName =
    (jsonData.exposeErrors?.variableName as string | null | undefined) ??
    "hdx_query_errors";
  const { datasource, queryMock } = setupDataSourceMock({
    customInstanceSettings: { ...MockDataSourceInstanceSettings, jsonData },
    // The dashboard always has a variable with the configured name, so only
    // the settings themselves can stop the write.
    variables: [
      {
        ...initialCustomVariableModelState,
        name: configuredName,
        current: { value: "[]", text: "", selected: true },
      },
    ],
  });
  queryMock.mockReturnValue(
    of({ data: [], errors: [{ message: "boom", status: "error" }] })
  );
  await firstValueFrom(
    datasource.query({
      targets: [{ rawSql: "select 1", refId: "A" }],
    } as DataQueryRequest<HdxQuery>)
  );
}

describe("error exposure: the config editor and the runtime agree", () => {
  const partial = jest
    .spyOn(locationService, "partial")
    .mockImplementation(() => {});

  beforeEach(() => {
    partial.mockClear();
  });

  it.each(cases)("$name", async ({ stored, records }) => {
    const jsonData = jsonDataWith(stored);

    const editor = renderEditor(jsonData);
    await reportQueryError(jsonData);

    expect({
      editorShowsRecording: editor.recording,
      runtimeWroteUrl: partial.mock.calls.length > 0,
    }).toEqual({ editorShowsRecording: records, runtimeWroteUrl: records });
    if (records) {
      const [params, replace] = partial.mock.calls[0];
      const key = `var-${editor.variableName}`;
      expect(Object.keys(params)).toEqual([key]);
      expect(JSON.parse(params[key] as string)[0].message).toContain("boom");
      expect(replace).toBe(true);
    }
  });
});
