import { firstValueFrom, of } from "rxjs";
import {
  CoreApp,
  DataQueryRequest,
  dateTime,
  toDataFrame,
} from "@grafana/data";
import {
  MockDataSourceInstanceSettings,
  setupDataSourceMock,
} from "__mocks__/datasource";
import { adHocTableVariable, fooVariable } from "./__mocks__/variable";
import { AdHocFilterKeys, HdxQuery } from "./types";
import {
  DataSource,
  qualifiedTableName,
  splitTableName,
} from "./datasource";
import {
  AD_HOC_KEYS_TTL_MS,
  AD_HOC_PRELOAD_LOOKBACK_SECONDS,
  AD_HOC_PRELOAD_ROUND_INTERVAL,
} from "./constants";

describe("HdxDataSource", () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  describe("When performing metricFindQuery", () => {
    beforeEach(() => {
      jest.clearAllMocks();
    });

    const cases: Array<{
      name: string;
      response: any;
      expected: any;
    }> = [
      {
        name: "it should return values",
        response: {
          fields: [{ name: "values", type: "number", values: [100, 200] }],
        },
        expected: [
          { text: 100, value: 100 },
          { text: 200, value: 200 },
        ],
      },
      {
        name: "it should return identified values",
        response: {
          fields: [
            { name: "ids", type: "number", values: [1, 2] },
            { name: "values", type: "number", values: [100, 200] },
          ],
        },
        expected: [
          { text: 100, value: 1 },
          { text: 200, value: 2 },
        ],
      },
    ];

    const { datasource, queryMock } = setupDataSourceMock({});

    test.each(cases)("$name", async ({ response, expected }) => {
      queryMock.mockImplementation((_) =>
        of({ data: [toDataFrame(response)] })
      );
      const actual = await datasource.metricFindQuery("mock", {});
      expect(actual).toEqual(expected);
    });
  });

  const filterQueryCases: Array<{ query: string; valid: boolean }> = [
    { query: "", valid: false },
    { query: "select 1;", valid: true },
  ];

  test.each(filterQueryCases)(
    "should filter out invalid query",
    ({ query, valid }) => {
      const { datasource } = setupDataSourceMock({});
      const actual = datasource.filterQuery({
        refId: "",
        rawSql: query,
        round: "",
        querySettings: [],
      });
      expect(actual).toEqual(valid);
    }
  );

  it("should interpolate variables in the query", async () => {
    const { datasource } = setupDataSourceMock({
      variables: [fooVariable],
    });
    const actual = datasource.applyTemplateVariables(
      {
        refId: "",
        rawSql: "foo $foo",
        round: "",
        querySettings: [],
      },
      {}
    );
    expect(actual.rawSql).toEqual("foo templatedFoo");
  });

  describe("adHocTable on the request", () => {
    const query: HdxQuery = {
      refId: "A",
      rawSql: "SELECT 1 WHERE $__adHocFilter()",
      round: "",
      querySettings: [],
    };
    const filter = { key: "userAgent", operator: "=", value: "x" };

    it("is the qualified ad hoc table when there are filters", () => {
      const { datasource } = setupDataSourceMock({
        variables: [adHocTableVariable],
      });
      const given = { ...query };
      const actual = datasource.applyTemplateVariables(given, {}, [filter]);
      expect(actual.adHocTable).toEqual("sample.table");
      expect(given).toEqual(query);
    });

    it("is unset without filters", () => {
      const { datasource } = setupDataSourceMock({
        variables: [adHocTableVariable],
      });
      expect(
        datasource.applyTemplateVariables(query, {}, []).adHocTable
      ).toBeUndefined();
    });

    it("is unset when the table variable does not resolve", () => {
      const { datasource } = setupDataSourceMock({ variables: [] });
      expect(
        datasource.applyTemplateVariables(query, {}, [filter]).adHocTable
      ).toBeUndefined();
    });
  });

  describe("ad hoc filtering", () => {
    beforeEach(() => {
      jest.clearAllMocks();
    });
    const { datasource, queryMock } = setupDataSourceMock({
      variables: [adHocTableVariable],
    });
    const getKeysMock = jest.spyOn(datasource.metadataProvider, "tableKeys");
    // These cases exercise value and synthetic-entry handling on a keyed
    // table. Without a stub the first `queryMock` answer would be consumed by
    // the primary-key lookup and memoized on this shared datasource, changing
    // the branch every later case takes.
    jest
      .spyOn(datasource.metadataProvider, "primaryKey")
      .mockResolvedValue("ts");

    it("should return keys", async () => {
      let response = ["key1", "key2", "key3"].map(
        (k) => ({ text: k, value: k, type: "String" } as AdHocFilterKeys)
      );
      getKeysMock.mockReturnValue(Promise.resolve(response));
      queryMock.mockReturnValue(of({ data: [] }));
      let keys = await datasource.getTagKeys();

      expect(keys).toEqual(response);
    });

    it("should not return values", async () => {
      let response = ["key1", "key2", "key3"].map(
        (k) => ({ text: k, value: k, type: "String" } as AdHocFilterKeys)
      );
      getKeysMock.mockReturnValue(Promise.resolve(response));
      let values = await datasource.getTagValues({ key: "key", filters: [] });

      expect(values).toEqual([]);
    });

    it("should  return values", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve(
          ["key1", "key2", "key3"].map(
            (k) => ({ text: k, value: k, type: "String" } as AdHocFilterKeys)
          )
        )
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: [100, 200] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([100, 200].map((k) => ({ text: k, value: k })));
    });

    it("should keep a numeric zero value", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "key1", value: "key1", type: "Nullable(UInt8)" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: [1, 0] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([
        { text: 1, value: 1 },
        { text: 0, value: 0 },
        { text: "__null__", value: "__null__" },
      ]);
    });

    it("should drop NaN but keep infinities", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "key1", value: "key1", type: "Float64" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: [1, NaN, 0, Infinity, -Infinity] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual(
        [1, 0, Infinity, -Infinity].map((v) => ({ text: v, value: v }))
      );
    });

    it("should append synthetic null for a Nullable column type even without null rows", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "key1", value: "key1", type: "Nullable(String)" },
          { text: "key2", value: "key2", type: "String" },
          { text: "key3", value: "key3", type: "String" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["a", "b"] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([
        { text: "a", value: "a" },
        { text: "b", value: "b" },
        { text: "__null__", value: "__null__" },
      ]);
    });

    it("should not append synthetic null for a non-Nullable column type", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve(
          ["key1", "key2", "key3"].map(
            (k) => ({ text: k, value: k, type: "String" } as AdHocFilterKeys)
          )
        )
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["a", "b"] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([
        { text: "a", value: "a" },
        { text: "b", value: "b" },
      ]);
    });

    it("should drop raw null entries from a non-Nullable column's value list", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve(
          ["key1", "key2", "key3"].map(
            (k) => ({ text: k, value: k, type: "String" } as AdHocFilterKeys)
          )
        )
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: [null] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([]);
    });

    it("should return an empty list without error for an empty successful response", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve(
          ["key1", "key2", "key3"].map(
            (k) => ({ text: k, value: k, type: "String" } as AdHocFilterKeys)
          )
        )
      );
      queryMock.mockReturnValue(of({ data: [] }));
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([]);
    });

    it("should return empty value", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve(
          ["key1", "key2", "key3"].map(
            (k) => ({ text: k, value: k, type: "String" } as AdHocFilterKeys)
          )
        )
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: [""] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([{ text: "__empty__", value: "__empty__" }]);
    });

    it("should return empty and synthetic value", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve(
          ["key1", "key2", "key3"].map(
            (k) => ({ text: k, value: k, type: "String" } as AdHocFilterKeys)
          )
        )
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["", "__empty__"] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([{ text: "__empty__", value: "__empty__" }]);
    });
    it("should dedupe a raw '__null__' value against the type-gated synthetic null", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "key1", value: "key1", type: "Nullable(String)" },
          { text: "key2", value: "key2", type: "String" },
          { text: "key3", value: "key3", type: "String" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: [null, "__null__"] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([{ text: "__null__", value: "__null__" }]);
    });
    it("should return empty, null and both synthetic values for a Nullable column", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "key1", value: "key1", type: "Nullable(String)" },
          { text: "key2", value: "key2", type: "String" },
          { text: "key3", value: "key3", type: "String" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: [null, "__null__", "", "__empty__"] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([
        { text: "__empty__", value: "__empty__" },
        { text: "__null__", value: "__null__" },
      ]);
    });

    it("should use arrayJoin for array type columns", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "key1", value: "key1", type: "Array(String)" },
          { text: "key2", value: "key2", type: "String" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["tag1", "tag2", "tag3"] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([
        { text: "tag1", value: "tag1" },
        { text: "tag2", value: "tag2" },
        { text: "tag3", value: "tag3" },
      ]);
    });

    it("should not use arrayJoin for non-array type columns", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "key1", value: "key1", type: "String" },
          { text: "key2", value: "key2", type: "Nullable(String)" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["value1", "value2"] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "key1", filters: [] });

      expect(values).toEqual([
        { text: "value1", value: "value1" },
        { text: "value2", value: "value2" },
      ]);
    });

    it("should handle Array(Nullable(String)) type", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "tags", value: "tags", type: "Array(Nullable(String))" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["prod", "staging", "dev"] }],
            }),
          ],
        })
      );
      let values = await datasource.getTagValues({ key: "tags", filters: [] });

      expect(values).toEqual([
        { text: "prod", value: "prod" },
        { text: "staging", value: "staging" },
        { text: "dev", value: "dev" },
      ]);
    });

    it("should expand map type columns into individual keys", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "column1", value: "column1", type: "String" },
          { text: "labels", value: "labels", type: "Map(String, String)" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["env", "region", "team"] }],
            }),
          ],
        })
      );

      let keys = await datasource.getTagKeys();

      expect(keys).toContainEqual({
        text: "column1",
        value: "column1",
        type: "String",
      });
      expect(keys).toContainEqual({
        text: "labels['env']",
        value: "labels['env']",
        type: "Map(String, String)",
      });
      expect(keys).toContainEqual({
        text: "labels['region']",
        value: "labels['region']",
        type: "Map(String, String)",
      });
      expect(keys).toContainEqual({
        text: "labels['team']",
        value: "labels['team']",
        type: "Map(String, String)",
      });
    });

    it("should handle map key syntax in getTagValues", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "labels", value: "labels", type: "Map(String, String)" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["prod", "dev", "staging"] }],
            }),
          ],
        })
      );

      let values = await datasource.getTagValues({
        key: "labels['env']",
        filters: [],
      });

      expect(values).toEqual([
        { text: "prod", value: "prod" },
        { text: "dev", value: "dev" },
        { text: "staging", value: "staging" },
      ]);
    });

    it("should handle nullable map type", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          {
            text: "metadata",
            value: "metadata",
            type: "Map(String, Nullable(String))",
          },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["key1", "key2"] }],
            }),
          ],
        })
      );

      let keys = await datasource.getTagKeys();

      expect(keys).toContainEqual({
        text: "metadata['key1']",
        value: "metadata['key1']",
        type: "Map(String, Nullable(String))",
      });
      expect(keys).toContainEqual({
        text: "metadata['key2']",
        value: "metadata['key2']",
        type: "Map(String, Nullable(String))",
      });
    });

    it("should append synthetic null for a map key on a Map(String, Nullable(String)) column", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          {
            text: "metadata",
            value: "metadata",
            type: "Map(String, Nullable(String))",
          },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["prod", "dev"] }],
            }),
          ],
        })
      );

      let values = await datasource.getTagValues({
        key: "metadata['env']",
        filters: [],
      });

      expect(values).toEqual([
        { text: "prod", value: "prod" },
        { text: "dev", value: "dev" },
        { text: "__null__", value: "__null__" },
      ]);
    });

    it("should not append synthetic null for a map key on a Map(String, String) column", async () => {
      getKeysMock.mockReturnValue(
        Promise.resolve([
          { text: "labels", value: "labels", type: "Map(String, String)" },
        ] as AdHocFilterKeys[])
      );
      queryMock.mockReturnValue(
        of({
          data: [
            toDataFrame({
              fields: [{ values: ["prod", "dev"] }],
            }),
          ],
        })
      );

      let values = await datasource.getTagValues({
        key: "labels['env']",
        filters: [],
      });

      expect(values).toEqual([
        { text: "prod", value: "prod" },
        { text: "dev", value: "dev" },
      ]);
    });
  });

  describe("splitTableName", () => {
    test.each([
      { name: "logs", parts: ["logs"] },
      { name: "akamai.logs", parts: ["akamai", "logs"] },
      { name: "akamai.`logs#redacted`", parts: ["akamai", "logs#redacted"] },
      { name: "`akamai`.`logs`", parts: ["akamai", "logs"] },
      { name: '"akamai"."logs"', parts: ["akamai", "logs"] },
      { name: "akamai.`my.logs`", parts: ["akamai", "my.logs"] },
      { name: "`my.logs`", parts: ["my.logs"] },
      { name: "`a.b`.c", parts: ["a.b", "c"] },
      { name: "akamai . `logs`", parts: ["akamai", "logs"] },
      { name: "a.b.c", parts: ["a", "b.c"] },
    ])("$name", ({ name, parts }) => {
      expect(splitTableName(name)).toEqual(parts);
    });
  });

  describe("qualifiedTableName", () => {
    test.each([
      { name: "logs", qualified: "sample.logs" },
      { name: "akamai.logs", qualified: "akamai.logs" },
      { name: "akamai.logs#redacted", qualified: "akamai.`logs#redacted`" },
      { name: "akamai.`logs#redacted`", qualified: "akamai.`logs#redacted`" },
      { name: "`my.logs`", qualified: "sample.`my.logs`" },
      { name: "my-db.logs", qualified: "`my-db`.logs" },
      { name: '"a`b".logs', qualified: undefined },
    ])("$name", ({ name, qualified }) => {
      expect(qualifiedTableName(name, "sample")).toBe(qualified);
    });
  });

  describe("ad hoc values for a quoted table name or custom view", () => {
    const SYSTEM_TABLES: Record<string, string> = {
      "akamai.logs": "_timestamp",
      "akamai.logs#redacted": "_timestamp",
      "akamai.my.logs": "_timestamp",
      "sample.logs#redacted": "_timestamp",
      "sample.my.logs": "_timestamp",
    };
    const PK_LOOKUP = /database='([^']*)' AND table ='([^']*)'/;

    function setup(table: string) {
      const variable = {
        ...adHocTableVariable,
        current: { value: table, text: table, selected: true },
        options: [{ value: table, text: table, selected: true }],
      };
      const mock = setupDataSourceMock({ variables: [variable] });
      jest
        .spyOn(mock.datasource.metadataProvider, "tableKeys")
        .mockResolvedValue([
          { text: "reqHost", value: "reqHost", type: "String" },
        ] as AdHocFilterKeys[]);
      mock.queryMock.mockImplementation((request) => {
        const lookup = request.targets[0].rawSql.match(PK_LOOKUP);
        const values = lookup
          ? [SYSTEM_TABLES[`${lookup[1]}.${lookup[2]}`]].filter(Boolean)
          : ["a.example.com"];
        return of({ data: [toDataFrame({ fields: [{ values }] })] });
      });
      queryMock = mock.queryMock;
      return mock;
    }

    // queryMock is shared by every DataSource in this file; put back the
    // default answer so the fake cluster does not leak into later cases.
    let queryMock: jest.Mock | undefined;
    afterEach(() => queryMock?.mockReturnValue(of({ data: [] })));

    const cases = [
      { table: "akamai.logs", from: "akamai.logs" },
      { table: "akamai.`logs#redacted`", from: "akamai.`logs#redacted`" },
      { table: "akamai.logs#redacted", from: "akamai.`logs#redacted`" },
      { table: "akamai.`logs`", from: "akamai.logs" },
      { table: "`akamai`.`logs`", from: "akamai.logs" },
      { table: '"akamai"."logs"', from: "akamai.logs" },
      { table: "akamai.`my.logs`", from: "akamai.`my.logs`" },
      { table: "akamai . `logs`", from: "akamai.logs" },
      { table: "`logs#redacted`", from: "sample.`logs#redacted`" },
      { table: "logs#redacted", from: "sample.`logs#redacted`" },
      { table: "`my.logs`", from: "sample.`my.logs`" },
    ];

    test.each(cases)(
      "$table resolves its key and sends the value query",
      async ({ table, from }) => {
        const { datasource, queryMock } = setup(table);

        const values = await datasource.getTagValues({
          key: "reqHost",
          filters: [],
        });

        expect(values).toEqual([
          { text: "a.example.com", value: "a.example.com" },
        ]);
        const valueQuery = queryMock.mock.calls
          .map(([request]) => request.targets[0].rawSql)
          .find((sql: string) => !PK_LOOKUP.test(sql));
        expect(valueQuery).toContain(
          `FROM ${from} WHERE $__timeFilter(_timestamp) AND`
        );
      }
    );
  });

  // A naming profile publishes `userAgent` while the dashboard is open. The
  // value dropdown checks the key against the key list, so the new name must
  // pass that check once the list has expired, without a page reload.
  describe("ad hoc values for a name published while the page is open", () => {
    let queryMock: jest.Mock | undefined;
    let now: jest.SpyInstance<number, []> | undefined;
    afterEach(() => {
      queryMock?.mockReturnValue(of({ data: [] }));
      now?.mockRestore();
    });

    const describeResponse = (names: string[]) =>
      of({
        data: [
          toDataFrame({
            fields: [
              { values: names },
              { values: names.map(() => "String") },
              { values: names.map(() => "") },
              { values: names.map(() => "") },
            ],
          }),
        ],
      });

    it("offers values for it once the key list's TTL has passed", async () => {
      now = jest.spyOn(performance, "now").mockReturnValue(1_000);
      const mock = setupDataSourceMock({ variables: [adHocTableVariable] });
      queryMock = mock.queryMock;
      jest
        .spyOn(mock.datasource.metadataProvider, "primaryKey")
        .mockResolvedValue("ts");
      let names = ["UA"];
      mock.queryMock.mockImplementation((request) =>
        request.targets[0].rawSql.startsWith("DESCRIBE")
          ? describeResponse(names)
          : of({ data: [toDataFrame({ fields: [{ values: ["Mozilla"] }] })] })
      );
      const values = () =>
        mock.datasource.getTagValues({ key: "userAgent", filters: [] });

      expect(await values()).toEqual([]);

      names = ["UA", "userAgent"];
      now.mockReturnValue(1_000 + AD_HOC_KEYS_TTL_MS);
      expect(await values()).toEqual([{ text: "Mozilla", value: "Mozilla" }]);
    });
  });

  it("should process error", async () => {
    const { datasource, queryMock } = setupDataSourceMock({});
    queryMock.mockReturnValue(
      of({ data: [], errors: [{ message: "error message", status: "error" }] })
    );
    const req = {
      targets: [{ rawSql: "select 1", refId: String(Math.random()) }],
    } as DataQueryRequest<HdxQuery>;
    let a = await firstValueFrom(datasource.query(req));
    expect(a.errors![0].message).toBe("error message");
  });

  describe("error exposure", () => {
    const exposerSettings = (datasource: DataSource) =>
      (datasource as unknown as { errorExposer: { settings: unknown } })
        .errorExposer.settings;

    it("uses the defaults when exposeErrors is not stored", () => {
      const { datasource } = setupDataSourceMock({});
      expect(exposerSettings(datasource)).toEqual({
        enabled: true,
        variableName: "hdx_query_errors",
        maxCount: 5,
        ttl: 300,
      });
    });

    it("fills the missing keys of a partial block", () => {
      const { datasource } = setupDataSourceMock({
        customInstanceSettings: {
          ...MockDataSourceInstanceSettings,
          jsonData: {
            ...MockDataSourceInstanceSettings.jsonData,
            exposeErrors: { enabled: false },
          },
        },
      });
      expect(exposerSettings(datasource)).toEqual({
        enabled: false,
        variableName: "hdx_query_errors",
        maxCount: 5,
        ttl: 300,
      });
    });
  });

  describe("query settings", () => {
    it("should skip datasource-level entries that are not objects", async () => {
      const { datasource, queryMock } = setupDataSourceMock({
        customInstanceSettings: {
          ...MockDataSourceInstanceSettings,
          jsonData: {
            ...MockDataSourceInstanceSettings.jsonData,
            querySettings: [
              null,
              { setting: "hdx_query_max_rows", value: "1000" },
            ] as any,
          },
        },
      });
      queryMock.mockReturnValue(of({ data: [] }));
      const req = {
        targets: [{ rawSql: "select 1", refId: "A" }],
      } as DataQueryRequest<HdxQuery>;
      await firstValueFrom(datasource.query(req));
      expect(queryMock.mock.calls[0][0].targets[0].querySettings).toEqual([
        { setting: "hdx_query_max_rows", value: "1000" },
      ]);
    });

    it("should send a datasource-level entry with no value as an empty value", async () => {
      const { datasource, queryMock } = setupDataSourceMock({
        customInstanceSettings: {
          ...MockDataSourceInstanceSettings,
          jsonData: {
            ...MockDataSourceInstanceSettings.jsonData,
            querySettings: [
              { setting: "hdx_query_max_rows" },
              { setting: "hdx_query_max_columns", value: null },
              { setting: "hdx_query_max_execution_time", value: 30 },
            ] as any,
          },
        },
      });
      queryMock.mockReturnValue(of({ data: [] }));
      const req = {
        targets: [{ rawSql: "select 1", refId: "A" }],
      } as DataQueryRequest<HdxQuery>;
      await firstValueFrom(datasource.query(req));
      expect(queryMock.mock.calls[0][0].targets[0].querySettings).toEqual([
        { setting: "hdx_query_max_rows", value: "" },
        { setting: "hdx_query_max_columns", value: "" },
        { setting: "hdx_query_max_execution_time", value: "30" },
      ]);
    });

    it("should merge datasource-level and query-level settings", async () => {
      const { datasource, queryMock } = setupDataSourceMock({
        customInstanceSettings: {
          ...MockDataSourceInstanceSettings,
          jsonData: {
            ...MockDataSourceInstanceSettings.jsonData,
            querySettings: [{ setting: "hdx_query_max_rows", value: "1000" }],
          },
        },
      });
      queryMock.mockReturnValue(of({ data: [] }));
      const req = {
        targets: [
          {
            rawSql: "select 1",
            refId: "A",
            querySettings: [{ setting: "hdx_query_max_attempts", value: "5" }],
          },
        ],
      } as DataQueryRequest<HdxQuery>;
      await firstValueFrom(datasource.query(req));
      const sentTarget = queryMock.mock.calls[0][0].targets[0];
      expect(sentTarget.querySettings).toEqual(
        expect.arrayContaining([
          expect.objectContaining({
            setting: "hdx_query_max_rows",
            value: "1000",
          }),
          expect.objectContaining({
            setting: "hdx_query_max_attempts",
            value: "5",
          }),
        ])
      );
    });

    it("should allow query-level settings to override datasource-level", async () => {
      const { datasource, queryMock } = setupDataSourceMock({
        customInstanceSettings: {
          ...MockDataSourceInstanceSettings,
          jsonData: {
            ...MockDataSourceInstanceSettings.jsonData,
            querySettings: [{ setting: "hdx_query_max_rows", value: "1000" }],
          },
        },
      });
      queryMock.mockReturnValue(of({ data: [] }));
      const req = {
        targets: [
          {
            rawSql: "select 1",
            refId: "A",
            querySettings: [{ setting: "hdx_query_max_rows", value: "500" }],
          },
        ],
      } as DataQueryRequest<HdxQuery>;
      await firstValueFrom(datasource.query(req));
      const sentTarget = queryMock.mock.calls[0][0].targets[0];
      const maxRows = sentTarget.querySettings.find(
        (s: any) => s.setting === "hdx_query_max_rows"
      );
      expect(maxRows.value).toBe("500");
    });

    it("should filter out settings with empty setting name", async () => {
      const { datasource, queryMock } = setupDataSourceMock({});
      queryMock.mockReturnValue(of({ data: [] }));
      const req = {
        targets: [
          {
            rawSql: "select 1",
            refId: "A",
            querySettings: [
              { setting: "", value: "ignored" },
              { setting: "hdx_query_max_rows", value: "100" },
            ],
          },
        ],
      } as DataQueryRequest<HdxQuery>;
      await firstValueFrom(datasource.query(req));
      const sentTarget = queryMock.mock.calls[0][0].targets[0];
      expect(sentTarget.querySettings).toEqual([
        expect.objectContaining({
          setting: "hdx_query_max_rows",
          value: "100",
        }),
      ]);
      expect(
        sentTarget.querySettings.find((s: any) => s.setting === "")
      ).toBeUndefined();
    });

    it.each([
      ["datasource-level", { hdx_query_max_rows: "10" }, undefined],
      ["per-query", undefined, { hdx_query_max_rows: "10" }],
    ])(
      "should send the query when the %s querySettings is not an array",
      async (_, stored, perQuery) => {
        const { datasource, queryMock } = setupDataSourceMock({
          customInstanceSettings: {
            ...MockDataSourceInstanceSettings,
            jsonData: {
              ...MockDataSourceInstanceSettings.jsonData,
              querySettings: stored as any,
            },
          },
        });
        queryMock.mockReturnValue(of({ data: [] }));
        const req = {
          targets: [{ rawSql: "select 1", refId: "A", querySettings: perQuery }],
        } as any as DataQueryRequest<HdxQuery>;
        await firstValueFrom(datasource.query(req));
        expect(queryMock.mock.calls[0][0].targets[0].querySettings).toEqual([]);
      }
    );

    it("should handle empty querySettings arrays", async () => {
      const { datasource, queryMock } = setupDataSourceMock({});
      queryMock.mockReturnValue(of({ data: [] }));
      const req = {
        targets: [
          {
            rawSql: "select 1",
            refId: "A",
            querySettings: [],
          },
        ],
      } as unknown as DataQueryRequest<HdxQuery>;
      await firstValueFrom(datasource.query(req));
      const sentTarget = queryMock.mock.calls[0][0].targets[0];
      expect(sentTarget.querySettings).toEqual([]);
    });

    it("should handle undefined querySettings on target", async () => {
      const { datasource, queryMock } = setupDataSourceMock({});
      queryMock.mockReturnValue(of({ data: [] }));
      const req = {
        targets: [
          {
            rawSql: "select 1",
            refId: "A",
          },
        ],
      } as DataQueryRequest<HdxQuery>;
      await firstValueFrom(datasource.query(req));
      const sentTarget = queryMock.mock.calls[0][0].targets[0];
      expect(sentTarget.querySettings).toEqual([]);
    });

    it("should replace template variables in setting values", async () => {
      const { datasource, queryMock } = setupDataSourceMock({
        variables: [fooVariable],
      });
      queryMock.mockReturnValue(of({ data: [] }));
      const req = {
        targets: [
          {
            rawSql: "select 1",
            refId: "A",
            querySettings: [
              { setting: "hdx_query_admin_comment", value: "$foo" },
            ],
          },
        ],
      } as DataQueryRequest<HdxQuery>;
      await firstValueFrom(datasource.query(req));
      const sentTarget = queryMock.mock.calls[0][0].targets[0];
      const comment = sentTarget.querySettings.find(
        (s: any) => s.setting === "hdx_query_admin_comment"
      );
      expect(comment.value).toBe("templatedFoo");
    });

    describe("hydrolix-namespaced synthetic variables", () => {
      it("expands ${__hydrolix.panel.id}, .panel.name, .app, .ref_id in a dashboard context", async () => {
        const { datasource, queryMock } = setupDataSourceMock({});
        queryMock.mockReturnValue(of({ data: [] }));
        const req = {
          app: "dashboard",
          panelId: 12,
          panelName: "Throughput",
          targets: [
            {
              rawSql: "select 1",
              refId: "A",
              querySettings: [
                {
                  setting: "hdx_query_admin_comment",
                  value:
                    "p=${__hydrolix.panel.id};n=${__hydrolix.panel.name};a=${__hydrolix.app};r=${__hydrolix.ref_id}",
                },
              ],
            },
          ],
        } as unknown as DataQueryRequest<HdxQuery>;
        await firstValueFrom(datasource.query(req));
        const sentTarget = queryMock.mock.calls[0][0].targets[0];
        const comment = sentTarget.querySettings.find(
          (s: any) => s.setting === "hdx_query_admin_comment"
        );
        expect(comment.value).toBe("p=12;n=Throughput;a=dashboard;r=A");
      });

      it("expands missing panelId / panelName to empty strings (Explore-like context)", async () => {
        const { datasource, queryMock } = setupDataSourceMock({});
        queryMock.mockReturnValue(of({ data: [] }));
        const req = {
          app: "explore",
          // panelId and panelName intentionally undefined
          targets: [
            {
              rawSql: "select 1",
              refId: "A",
              querySettings: [
                {
                  setting: "hdx_query_admin_comment",
                  value:
                    "p=${__hydrolix.panel.id};n=${__hydrolix.panel.name};a=${__hydrolix.app}",
                },
              ],
            },
          ],
        } as unknown as DataQueryRequest<HdxQuery>;
        await firstValueFrom(datasource.query(req));
        const sentTarget = queryMock.mock.calls[0][0].targets[0];
        const comment = sentTarget.querySettings.find(
          (s: any) => s.setting === "hdx_query_admin_comment"
        );
        expect(comment.value).toBe("p=;n=;a=explore");
      });

      it("reflects annotation context via __hydrolix.app and __hydrolix.ref_id", async () => {
        const { datasource, queryMock } = setupDataSourceMock({});
        queryMock.mockReturnValue(of({ data: [] }));
        const req = {
          app: "annotation",
          targets: [
            {
              rawSql: "select 1",
              refId: "Anno",
              querySettings: [
                {
                  setting: "hdx_query_admin_comment",
                  value: "a=${__hydrolix.app};r=${__hydrolix.ref_id}",
                },
              ],
            },
          ],
        } as unknown as DataQueryRequest<HdxQuery>;
        await firstValueFrom(datasource.query(req));
        const sentTarget = queryMock.mock.calls[0][0].targets[0];
        const comment = sentTarget.querySettings.find(
          (s: any) => s.setting === "hdx_query_admin_comment"
        );
        expect(comment.value).toBe("a=annotation;r=Anno");
      });

      it("treats panelId=0 as a present id (not as the empty-fallback)", async () => {
        const { datasource, queryMock } = setupDataSourceMock({});
        queryMock.mockReturnValue(of({ data: [] }));
        const req = {
          app: "dashboard",
          panelId: 0,
          panelName: "",
          targets: [
            {
              rawSql: "select 1",
              refId: "A",
              querySettings: [
                {
                  setting: "hdx_query_admin_comment",
                  value: "p=${__hydrolix.panel.id};n=${__hydrolix.panel.name}",
                },
              ],
            },
          ],
        } as unknown as DataQueryRequest<HdxQuery>;
        await firstValueFrom(datasource.query(req));
        const sentTarget = queryMock.mock.calls[0][0].targets[0];
        const comment = sentTarget.querySettings.find(
          (s: any) => s.setting === "hdx_query_admin_comment"
        );
        expect(comment.value).toBe("p=0;n=");
      });
    });
  });

  describe("annotation request retag", () => {
    beforeEach(() => {
      jest.clearAllMocks();
    });

    const realRange = {
      from: { valueOf: () => 1 } as any,
      to: { valueOf: () => 2 } as any,
      raw: { from: "now-1h", to: "now" },
    } as any;

    function buildRequest(
      targets: Array<Partial<HdxQuery>>,
      overrides: Partial<DataQueryRequest<HdxQuery>> = {}
    ): DataQueryRequest<HdxQuery> {
      return {
        app: CoreApp.Dashboard,
        range: realRange,
        targets: targets.map(
          (t, i) =>
            ({
              refId: `R${i}`,
              rawSql: "SELECT 1",
              round: "",
              querySettings: [],
              ...t,
            } as HdxQuery)
        ),
        filters: [],
        ...overrides,
      } as DataQueryRequest<HdxQuery>;
    }

    it("retags annotation requests to app='annotation' before super.query", async () => {
      const { datasource, queryMock } = setupDataSourceMock({});
      queryMock.mockReturnValue(of({ data: [] }));

      const req = buildRequest([{ source: "annotation" }]);
      await firstValueFrom(datasource.query(req));

      expect(queryMock.mock.calls[0][0].app).toBe("annotation");
    });

    it("does not retag panel requests", async () => {
      const { datasource, queryMock } = setupDataSourceMock({});
      queryMock.mockReturnValue(of({ data: [] }));

      const req = buildRequest([{}]);
      await firstValueFrom(datasource.query(req));

      expect(queryMock.mock.calls[0][0].app).toBe(CoreApp.Dashboard);
    });

    it("passes the request's filters straight through to super.query", async () => {
      const { datasource, queryMock } = setupDataSourceMock({});
      queryMock.mockReturnValue(of({ data: [] }));

      const panelFilters = [{ key: "k", operator: "=", value: "v" }];
      await firstValueFrom(
        datasource.query(buildRequest([{}], { filters: panelFilters as any }))
      );

      expect(queryMock.mock.calls[0][0].filters).toEqual(panelFilters);
    });

    it("does not mutate the original DataQueryRequest", async () => {
      const { datasource, queryMock } = setupDataSourceMock({});
      queryMock.mockReturnValue(of({ data: [] }));

      const req = buildRequest([{ source: "annotation" }]);
      const originalApp = req.app;
      const originalTargets = req.targets;

      await firstValueFrom(datasource.query(req));

      expect(req.app).toBe(originalApp);
      expect(req.targets).toBe(originalTargets);
    });
  });

  const STRING_KEY = {
    text: "key1",
    value: "key1",
    type: "String",
  } as AdHocFilterKeys;
  const MAP_KEY = {
    text: "labels",
    value: "labels",
    type: "Map(String, String)",
  } as AdHocFilterKeys;

  /**
   * One builder for every preload test. `primaryKey` is what the memoized
   * lookup resolves to ("ts" for a keyed table, "" for a keyless one) or a
   * rejection when the lookup itself fails; `keys` is the DESCRIBE result;
   * `values` is the single-column response every preload query returns.
   */
  function setupPreloadMock({
    primaryKey = "ts",
    keys = [STRING_KEY],
    values = [],
  }: {
    primaryKey?: string | Error;
    keys?: AdHocFilterKeys[];
    values?: unknown[];
  } = {}) {
    const mock = setupDataSourceMock({ variables: [adHocTableVariable] });
    jest
      .spyOn(mock.datasource.metadataProvider, "tableKeys")
      .mockReturnValue(Promise.resolve(keys));
    const primaryKeyMock = jest
      .spyOn(mock.datasource.metadataProvider, "primaryKey")
      .mockImplementation(() =>
        primaryKey instanceof Error
          ? Promise.reject(primaryKey)
          : Promise.resolve(primaryKey)
      );
    mock.queryMock.mockReturnValue(
      of({ data: [toDataFrame({ fields: [{ values }] })] })
    );
    return { ...mock, primaryKeyMock };
  }

  function makeRange(fromMs: number, toMs: number) {
    const from = dateTime(fromMs);
    const to = dateTime(toMs);
    return { from, to, raw: { from, to } };
  }

  describe("preload time range capping", () => {
    beforeEach(() => {
      jest.clearAllMocks();
    });

    it("caps a 90-day range to the trailing 24h for getTagValues", async () => {
      const { datasource, queryMock } = setupPreloadMock();

      const to = 1_700_000_000_000;
      const from = to - 90 * 24 * 60 * 60 * 1000;
      await datasource.getTagValues({
        key: "key1",
        filters: [],
        timeRange: makeRange(from, to) as any,
      });

      const sentRange = queryMock.mock.calls[0][0].range;
      expect(sentRange.from.valueOf()).toBe(
        to - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
      expect(sentRange.to.valueOf()).toBe(to);
    });

    it("leaves a 6-hour range untouched for getTagValues", async () => {
      const { datasource, queryMock } = setupPreloadMock();

      const to = 1_700_000_000_000;
      const from = to - 6 * 60 * 60 * 1000;
      await datasource.getTagValues({
        key: "key1",
        filters: [],
        timeRange: makeRange(from, to) as any,
      });

      const sentRange = queryMock.mock.calls[0][0].range;
      expect(sentRange.from.valueOf()).toBe(from);
      expect(sentRange.to.valueOf()).toBe(to);
    });

    // makeRange builds an absolute `raw`, so these two use relative
    // expressions: the cap must only rewrite `raw` on ranges it actually caps.
    it("preserves a relative raw range when nothing is capped", async () => {
      const { datasource, queryMock } = setupPreloadMock();

      const to = 1_700_000_000_000;
      const from = to - 6 * 60 * 60 * 1000;
      await datasource.getTagValues({
        key: "key1",
        filters: [],
        timeRange: {
          from: dateTime(from),
          to: dateTime(to),
          raw: { from: "now-6h", to: "now" },
        },
      } as any);

      const sentRange = queryMock.mock.calls[0][0].range;
      expect(sentRange.raw).toEqual({ from: "now-6h", to: "now" });
    });

    it("rewrites raw.from to the capped instant on a capped range", async () => {
      const { datasource, queryMock } = setupPreloadMock();

      const to = 1_700_000_000_000;
      const from = to - 90 * 24 * 60 * 60 * 1000;
      await datasource.getTagValues({
        key: "key1",
        filters: [],
        timeRange: {
          from: dateTime(from),
          to: dateTime(to),
          raw: { from: "now-90d", to: "now" },
        },
      } as any);

      const sentRange = queryMock.mock.calls[0][0].range;
      // The window is no longer "now-90d", so raw must not keep claiming it.
      expect(sentRange.raw.from.valueOf()).toBe(
        to - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
      expect(sentRange.raw.to).toBe("now");
    });

    it("caps the supplied range for getTagKeysForMap on a long dashboard range", async () => {
      const { datasource, queryMock } = setupPreloadMock({ keys: [MAP_KEY] });

      const to = 1_700_000_000_000;
      const from = to - 90 * 24 * 60 * 60 * 1000;
      await datasource.getTagKeysForMap(
        "labels",
        "sample.table",
        "ts",
        makeRange(from, to) as any
      );

      const sentRange = queryMock.mock.calls[0][0].range;
      expect(sentRange.from.valueOf()).toBe(
        to - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
      expect(sentRange.to.valueOf()).toBe(to);
    });

    it("caps range.raw.from alongside range.from for getTagValues", async () => {
      const { datasource, queryMock } = setupPreloadMock();

      const to = 1_700_000_000_000;
      const from = to - 90 * 24 * 60 * 60 * 1000;
      await datasource.getTagValues({
        key: "key1",
        filters: [],
        timeRange: makeRange(from, to) as any,
      });

      // `raw` is the unresolved form of the same window - leaving it at the
      // uncapped bound makes the returned TimeRange self-contradictory.
      const sentRange = queryMock.mock.calls[0][0].range;
      expect(sentRange.raw.from.valueOf()).toBe(
        to - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
      expect(sentRange.raw.to.valueOf()).toBe(to);
    });

    it("caps the tag-keys range supplied by Grafana for map-key discovery", async () => {
      const { datasource, queryMock } = setupPreloadMock({ keys: [MAP_KEY] });

      const to = 1_700_000_000_000;
      const from = to - 90 * 24 * 60 * 60 * 1000;
      await datasource.getTagKeys({
        filters: [],
        timeRange: makeRange(from, to) as any,
      });

      const sentRange = queryMock.mock.calls[0][0].range;
      expect(sentRange.from.valueOf()).toBe(
        to - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
      expect(sentRange.to.valueOf()).toBe(to);
    });

    // Defensive fallback, pinned here because its failure mode is silent:
    // every Grafana at or above the >=11.0.0 floor populates `timeRange` on
    // the tag-keys options, but an unresolved range yields a relative window,
    // no rows, and a column that vanishes from the dropdown without an error.
    // Covered end-to-end by adHocMapKeys.spec.ts.
    it("falls back to the template service range for tag-keys preload", async () => {
      const { datasource, queryMock, templateService } = setupPreloadMock({
        keys: [MAP_KEY],
      });

      const to = 1_700_000_000_000;
      const from = to - 90 * 24 * 60 * 60 * 1000;
      (templateService as any).timeRange = makeRange(from, to);

      await datasource.getTagKeys({ filters: [] });

      const sentRange = queryMock.mock.calls[0][0].range;
      expect(sentRange.to.valueOf()).toBe(to);
      expect(sentRange.from.valueOf()).toBe(
        to - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
    });

    // The read is off-contract (`timeRange` is not on the published
    // TemplateSrv type), so a reshaped value must be discarded rather than
    // consumed. Both clauses of the guard need their own fixture: `&&`
    // short-circuits, so a bad `from` alone never reaches the `to` check.
    //
    // The two fixtures fail differently, which is why the window assertion
    // carries the test rather than `.resolves`:
    //   - bad `from`: no `to` at all, so capPreloadTimeRange would throw on
    //     `range.to.valueOf()` and reject the whole getTagKeys promise;
    //   - bad `to`: arithmetic yields NaN instead of throwing, so the query
    //     would silently go out with a NaN bound.
    const malformedRanges: Array<[string, unknown]> = [
      ["from is not a date", { from: "not-a-datetime" }],
      [
        "to is not a date",
        { from: dateTime(1_700_000_000_000), to: "garbage" },
      ],
    ];

    it.each(malformedRanges)(
      "ignores a malformed template service range (%s)",
      async (_label, malformed) => {
        const { datasource, queryMock, templateService } = setupPreloadMock({
          keys: [MAP_KEY],
        });

        (templateService as any).timeRange = malformed;

        await expect(datasource.getTagKeys({ filters: [] })).resolves.toEqual(
          expect.any(Array)
        );

        // Neither fixture is a usable window, so a clean 24h span is the proof
        // that the fallback ran and the malformed value was not consumed.
        const sentRange = queryMock.mock.calls[0][0].range;
        expect(sentRange.to.valueOf() - sentRange.from.valueOf()).toBe(
          AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
        );
      }
    );

    // ZERO_TIME_RANGE means "this metadata query has no time macro". The
    // time-filtered statements carry $__timeFilter(), so the sentinel would
    // resolve to a 1970 window, return no rows, and silently erase the Map
    // column from the dropdown. Neither preload path may reach it while the
    // target table resolves a primary key.
    //
    // Both entry points must keep the *fallback*, not just the cap: the capping
    // tests above still pass when a call site bypasses adHocPreloadRange, so
    // each entry point needs its own no-range case. Losing the fallback on one
    // path is the regression that broke map-key discovery on Grafana 10.4.
    const noRangeEntryPoints: Array<
      [string, (ds: DataSource) => Promise<unknown>]
    > = [
      ["getTagKeys", (ds) => ds.getTagKeys({ filters: [] })],
      [
        "getTagValues",
        (ds) => ds.getTagValues({ key: "key1", filters: [] } as any),
      ],
    ];

    it.each(noRangeEntryPoints)(
      "falls back to a trailing 24h window for %s with no range",
      async (_label, call) => {
        // One setup serves both entry points: a Map column for key expansion
        // and a scalar column (plus a primary key) for value lookup.
        const { datasource, queryMock, templateService } = setupPreloadMock({
          keys: [MAP_KEY, STRING_KEY],
        });
        // Neither source offers a range: options carries none and the template
        // service has none either.
        expect((templateService as any).timeRange).toBeUndefined();

        await call(datasource);

        // A clean 24h span is the whole proof: with the fallback bypassed the
        // range degrades to ZERO_TIME_RANGE, whose span is 0.
        const sentRange = queryMock.mock.calls[0][0].range;
        expect(sentRange.to.valueOf() - sentRange.from.valueOf()).toBe(
          AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
        );
      }
    );
  });

  describe("configurable ad hoc lookback", () => {
    beforeEach(() => {
      jest.clearAllMocks();
    });

    const HOUR_MS = 60 * 60 * 1000;
    const DAY_MS = 24 * HOUR_MS;
    const TO = 1_700_000_000_000;

    function makeRange(fromMs: number, toMs: number) {
      const from = dateTime(fromMs);
      const to = dateTime(toMs);
      return { from, to, raw: { from, to } };
    }

    function setupLookbackMock(jsonDataOverrides: Record<string, unknown>) {
      const mock = setupDataSourceMock({
        variables: [adHocTableVariable],
        customInstanceSettings: {
          ...MockDataSourceInstanceSettings,
          jsonData: {
            ...MockDataSourceInstanceSettings.jsonData,
            ...jsonDataOverrides,
          },
        },
      });
      jest.spyOn(mock.datasource.metadataProvider, "tableKeys").mockReturnValue(
        Promise.resolve([
          { text: "labels", value: "labels", type: "Map(String, String)" },
          { text: "key1", value: "key1", type: "String" },
        ] as AdHocFilterKeys[])
      );
      jest
        .spyOn(mock.datasource.metadataProvider, "primaryKey")
        .mockReturnValue(Promise.resolve("ts"));
      mock.queryMock.mockReturnValue(of({ data: [] }));
      return mock;
    }

    async function valuesRange(
      jsonDataOverrides: Record<string, unknown>,
      timeRange?: ReturnType<typeof makeRange>
    ) {
      const { datasource, queryMock } = setupLookbackMock(jsonDataOverrides);
      await datasource.getTagValues({
        key: "key1",
        filters: [],
        timeRange,
      } as any);
      return queryMock.mock.calls[0][0];
    }

    it("caps a 6h range to a configured 1h lookback", async () => {
      const req = await valuesRange(
        { adHocTimeRangeLookback: "1h" },
        makeRange(TO - 6 * HOUR_MS, TO)
      );
      expect(req.range.from.valueOf()).toBe(TO - HOUR_MS);
      expect(req.range.to.valueOf()).toBe(TO);
    });

    it("falls back to a 1h window with no range and a 1h lookback", async () => {
      const req = await valuesRange({ adHocTimeRangeLookback: "1h" });
      expect(req.range.to.valueOf() - req.range.from.valueOf()).toBe(HOUR_MS);
    });

    // 7d: not advertised, but accepted for existing and provisioned values.
    it("leaves a 3-day range untouched with a 7d lookback", async () => {
      const req = await valuesRange(
        { adHocTimeRangeLookback: "7d" },
        makeRange(TO - 3 * DAY_MS, TO)
      );
      expect(req.range.from.valueOf()).toBe(TO - 3 * DAY_MS);
    });

    it("caps a 90-day range to a configured 7d lookback", async () => {
      const req = await valuesRange(
        { adHocTimeRangeLookback: "7d" },
        makeRange(TO - 90 * DAY_MS, TO)
      );
      expect(req.range.from.valueOf()).toBe(TO - 7 * DAY_MS);
      expect(req.targets[0].rawSql).toContain(
        `hdx_query_max_timerange_sec = ${7 * 86400 + 600}`
      );
    });

    // Provisioned values never pass through the config editor, so the runtime
    // fallback is the only guard: `24` must not become a 24-second window, and
    // a YAML number must not throw.
    it.each<[string, unknown]>([
      ["a bare number string", "24"],
      ["a provisioned number", 86400],
    ])("treats %s as the 24h default", async (_label, value) => {
      const req = await valuesRange(
        { adHocTimeRangeLookback: value },
        makeRange(TO - 90 * DAY_MS, TO)
      );
      expect(req.range.from.valueOf()).toBe(
        TO - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
      expect(req.targets[0].rawSql).toContain(
        "hdx_query_max_timerange_sec = 87000"
      );
    });

    it("treats an invalid lookback as the 24h default", async () => {
      const req = await valuesRange(
        { adHocTimeRangeLookback: "abc" },
        makeRange(TO - 90 * DAY_MS, TO)
      );
      expect(req.range.from.valueOf()).toBe(
        TO - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
      expect(req.targets[0].rawSql).toContain(
        "hdx_query_max_timerange_sec = 87000"
      );
    });

    it("sizes the getTagValues guardrail from the lookback", async () => {
      const req = await valuesRange({ adHocTimeRangeLookback: "1h" });
      expect(req.targets[0].rawSql).toContain(
        "hdx_query_max_timerange_sec = 4200"
      );
    });

    it("sizes the map-key guardrail and window from the lookback", async () => {
      const { datasource, queryMock } = setupLookbackMock({
        adHocTimeRangeLookback: "1h",
      });
      await datasource.getTagKeys({
        filters: [],
        timeRange: makeRange(TO - 6 * HOUR_MS, TO) as any,
      });
      const req = queryMock.mock.calls[0][0];
      expect(req.targets[0].rawSql).toContain("mapKeys(labels)");
      expect(req.targets[0].rawSql).toContain(
        "hdx_query_max_timerange_sec = 4200"
      );
      expect(req.range.from.valueOf()).toBe(TO - HOUR_MS);
    });

    it("ignores a stale adHocDefaultTimeRange left in jsonData", async () => {
      // What an old `now-5m` backfill looks like after Grafana stores it.
      const stale = JSON.parse(
        JSON.stringify({
          adHocDefaultTimeRange: {
            from: dateTime(TO - 5 * 60 * 1000),
            to: dateTime(TO),
            raw: { from: "now-5m", to: "now" },
          },
        })
      );
      const req = await valuesRange(stale);
      expect(req.range.to.valueOf() - req.range.from.valueOf()).toBe(
        AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
      expect(req.targets[0].rawSql).toContain(
        "hdx_query_max_timerange_sec = 87000"
      );
    });
  });

  describe("preload on a table with no primary key", () => {
    beforeEach(() => {
      jest.clearAllMocks();
    });

    const NINETY_DAYS = {
      from: dateTime(1_700_000_000_000 - 90 * 24 * 3600 * 1000),
      to: dateTime(1_700_000_000_000),
      raw: { from: "now-90d", to: "now" },
    };
    const SETTINGS_SUFFIX =
      "SETTINGS timeout_overflow_mode = 'break', hdx_query_max_timerange_sec = 87000";

    // No range passed means executeQuery substitutes ZERO_TIME_RANGE, a
    // zero-width 1970 window - correct only because the keyless statement
    // carries no time macro to expand against it.
    function expectZeroRange(request: DataQueryRequest<HdxQuery>) {
      expect(request.range.from.valueOf()).toBe(0);
      expect(request.range.to.valueOf()).toBe(0);
    }

    it("getTagValues returns the response values without a time filter", async () => {
      const { datasource, queryMock } = setupPreloadMock({
        primaryKey: "",
        values: ["ok", "error"],
      });

      const values = await datasource.getTagValues({
        key: "key1",
        filters: [],
        timeRange: NINETY_DAYS,
      } as any);

      expect(values).toEqual([
        { text: "ok", value: "ok" },
        { text: "error", value: "error" },
      ]);

      expect(queryMock).toHaveBeenCalledTimes(1);
      const request = queryMock.mock.calls[0][0];
      expect(request.targets[0].rawSql).not.toContain("$__timeFilter");
      expect(request.targets[0].rawSql).toContain("topK(100)(key1)");
      expect(request.targets[0].rawSql).toContain("$__adHocFilter()");
      expect(request.targets[0].rawSql.endsWith(SETTINGS_SUFFIX)).toBe(true);
      expectZeroRange(request);
    });

    it("getTagValues still gates the synthetic values", async () => {
      const { datasource } = setupPreloadMock({
        primaryKey: "",
        keys: [{ ...STRING_KEY, type: "Nullable(String)" } as AdHocFilterKeys],
        values: ["ok", ""],
      });

      const values = await datasource.getTagValues({
        key: "key1",
        filters: [],
      } as any);

      expect(values).toEqual([
        { text: "ok", value: "ok" },
        { text: "__empty__", value: "__empty__" },
        { text: "__null__", value: "__null__" },
      ]);
    });

    it("getTagKeysForMap builds the keyless statement and passes no range", async () => {
      const { datasource, queryMock } = setupPreloadMock({
        primaryKey: "",
        keys: [MAP_KEY],
        values: ["env"],
      });

      const result = await datasource.getTagKeysForMap(
        "labels",
        "sample.table",
        "",
        NINETY_DAYS as any
      );

      expect(result).toEqual({ key: "labels", val: ["labels['env']"] });

      const request = queryMock.mock.calls[0][0];
      expect(request.targets[0].rawSql).not.toContain("$__timeFilter");
      expect(request.targets[0].rawSql).toContain("mapKeys(labels)");
      expect(request.targets[0].rawSql.endsWith(SETTINGS_SUFFIX)).toBe(true);
      expectZeroRange(request);
    });

    // Only "" selects the keyless form. A failed lookup is a failure, not a
    // fact about the schema; turning it into an unfiltered scan would make
    // every transient cluster error scan the whole keyed table.
    it("getTagValues issues no preload when the primary-key lookup rejects", async () => {
      const { datasource, queryMock } = setupPreloadMock({
        primaryKey: new Error("Not enough privileges"),
        values: ["ok"],
      });

      const values = await datasource.getTagValues({
        key: "key1",
        filters: [],
        timeRange: NINETY_DAYS,
      } as any);

      expect(values).toEqual([]);
      expect(queryMock).not.toHaveBeenCalled();
    });

    // Map-key discovery never needed the frontend primary key before the
    // keyless form existed - its `$__timeFilter()` is resolved by the backend.
    // A failed frontend lookup therefore keeps exactly that path: keyed
    // statement, capped range, backend resolution. Only a positive "" may
    // drop the conjunct.
    it("getTagKeys falls back to the backend-resolved keyed statement when the primary-key lookup rejects", async () => {
      const { datasource, queryMock } = setupPreloadMock({
        primaryKey: new Error("Not enough privileges"),
        keys: [MAP_KEY, STRING_KEY],
        values: ["env"],
      });

      const keys = await datasource.getTagKeys({
        filters: [],
        timeRange: NINETY_DAYS,
      } as any);

      expect(keys.map((k) => k.value)).toEqual([
        `${MAP_KEY.value}['env']`,
        STRING_KEY.value,
      ]);
      expect(queryMock).toHaveBeenCalledTimes(1);
      const request = queryMock.mock.calls[0][0];
      expect(request.targets[0].rawSql).toContain("$__timeFilter() AND");
      expect(request.range.from.valueOf()).toBe(
        NINETY_DAYS.to.valueOf() - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
    });

    const threeMaps = ["labels", "attrs", "tags"].map(
      (name) =>
        ({ text: name, value: name, type: "Map(String, String)" }) as AdHocFilterKeys
    );

    it("getTagKeys resolves the primary key once for three keyless Map columns", async () => {
      const { datasource, queryMock, primaryKeyMock } = setupPreloadMock({
        primaryKey: "",
        keys: threeMaps,
        values: ["env"],
      });

      const keys = await datasource.getTagKeys({
        filters: [],
        timeRange: NINETY_DAYS,
      } as any);

      expect(primaryKeyMock).toHaveBeenCalledTimes(1);
      expect(queryMock).toHaveBeenCalledTimes(3);
      queryMock.mock.calls.forEach(([request]) => {
        expect(request.targets[0].rawSql).not.toContain("$__timeFilter");
        expectZeroRange(request);
      });
      expect(keys.map((k) => k.value)).toEqual([
        "labels['env']",
        "attrs['env']",
        "tags['env']",
      ]);
    });

    it("getTagKeys resolves the primary key once for three keyed Map columns", async () => {
      const { datasource, queryMock, primaryKeyMock } = setupPreloadMock({
        primaryKey: "ts",
        keys: threeMaps,
        values: ["env"],
      });

      const to = NINETY_DAYS.to.valueOf();
      await datasource.getTagKeys({
        filters: [],
        timeRange: NINETY_DAYS,
      } as any);

      expect(primaryKeyMock).toHaveBeenCalledTimes(1);
      expect(queryMock).toHaveBeenCalledTimes(3);
      queryMock.mock.calls.forEach(([request]) => {
        expect(request.targets[0].rawSql).toContain("$__timeFilter() AND");
        expect(request.range.from.valueOf()).toBe(
          to - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
        );
        expect(request.range.to.valueOf()).toBe(to);
      });
    });

    it("a keyed table still gets the capped range and 5m rounding", async () => {
      const { datasource, queryMock } = setupPreloadMock({
        primaryKey: "ts",
        values: ["ok"],
      });

      const to = NINETY_DAYS.to.valueOf();
      await datasource.getTagValues({
        key: "key1",
        filters: [],
        timeRange: NINETY_DAYS,
      } as any);

      const request = queryMock.mock.calls[0][0];
      expect(request.targets[0].rawSql).toContain("$__timeFilter(ts) AND");
      expect(request.range.from.valueOf()).toBe(
        to - AD_HOC_PRELOAD_LOOKBACK_SECONDS * 1000
      );
      expect(request.range.to.valueOf()).toBe(to);
      expect(request.targets[0].round).toBe(AD_HOC_PRELOAD_ROUND_INTERVAL);
    });
  });

  describe("validateQuery", () => {
    const context = {
      range: undefined,
      interval: "30s",
      filters: [{ key: "status", operator: "=", value: "ok" }],
    };

    it("posts the prepared query with resolved settings and the requestId", async () => {
      const { datasource } = setupDataSourceMock({
        customInstanceSettings: {
          ...MockDataSourceInstanceSettings,
          jsonData: {
            ...MockDataSourceInstanceSettings.jsonData,
            querySettings: [
              {
                setting: "hdx_query_admin_comment",
                value: "src=${__hydrolix.app}",
              },
            ],
          },
        },
      });
      const postResource = jest
        .spyOn(datasource, "postResource")
        .mockResolvedValue({ error: false, data: {} });

      await expect(
        datasource.validateQuery(
          {
            refId: "A",
            rawSql: "SELECT 1",
            round: "1m",
            querySettings: [{ setting: "max_threads", value: "4" }],
          } as HdxQuery,
          context,
          "req-1"
        )
      ).resolves.toEqual({});

      expect(postResource).toHaveBeenCalledWith(
        "validate",
        {
          data: {
            rawSql: "SELECT 1",
            range: undefined,
            interval: "30s",
            filters: context.filters,
            round: "1m",
            querySettings: [
              {
                setting: "hdx_query_admin_comment",
                value: "src=query-validation",
              },
              { setting: "max_threads", value: "4" },
            ],
          },
        },
        { requestId: "req-1", showErrorAlert: false }
      );
    });

    it("expands template variables and the panel's scoped variables before posting", async () => {
      const { datasource, templateService } = setupDataSourceMock({
        variables: [fooVariable],
      });
      const postResource = jest
        .spyOn(datasource, "postResource")
        .mockResolvedValue({ error: false, data: {} });
      const scopedVars = {
        __interval_ms: { text: "60000", value: "60000" },
      };

      await datasource.validateQuery(
        { refId: "A", rawSql: "SELECT * FROM $foo" } as HdxQuery,
        { ...context, scopedVars },
        "req-1"
      );

      expect(postResource.mock.calls[0][1]).toMatchObject({
        data: { rawSql: "SELECT * FROM templatedFoo" },
      });
      expect(templateService.replace).toHaveBeenCalledWith(
        "SELECT * FROM $foo",
        scopedVars
      );
    });

    it("resolves to undefined when a newer validation cancels the request", async () => {
      const { datasource } = setupDataSourceMock({});
      jest.spyOn(datasource, "postResource").mockRejectedValue({
        type: "cancelled",
        cancelled: true,
        data: null,
        status: -1,
        statusText: "Request was aborted",
      });

      await expect(
        datasource.validateQuery(
          { refId: "A", rawSql: "SELECT 1" } as HdxQuery,
          context,
          "req-1"
        )
      ).resolves.toBeUndefined();
    });

    it("rejects with the server's message when the request fails", async () => {
      const { datasource } = setupDataSourceMock({});
      jest.spyOn(datasource, "postResource").mockRejectedValue({
        status: 500,
        statusText: "Internal Server Error",
        data: { message: "An error occurred within the plugin" },
      });

      await expect(
        datasource.validateQuery(
          { refId: "A", rawSql: "SELECT 1" } as HdxQuery,
          context,
          "req-1"
        )
      ).rejects.toThrow("An error occurred within the plugin");
    });

    it("beautifies a reported query error", async () => {
      const { datasource } = setupDataSourceMock({});
      jest.spyOn(datasource, "postResource").mockResolvedValue({
        error: false,
        data: {
          error:
            'prefix {"error": "Code: 47. DB::Exception: Missing columns: \'nope\'. (UNKNOWN_IDENTIFIER)", "query": "SELECT nope"}',
        },
      });

      const result = await datasource.validateQuery(
        { refId: "A", rawSql: "SELECT nope" } as HdxQuery,
        context,
        "req-1"
      );

      expect(result).toEqual({ error: "Missing columns: 'nope'" });
    });

    it("keeps an error the beautifier does not recognise", async () => {
      const { datasource } = setupDataSourceMock({});
      const unrecognised =
        "Code: 1001. std::exception: an error with no message pattern";
      jest
        .spyOn(datasource, "postResource")
        .mockResolvedValue({ error: false, data: { error: unrecognised } });

      const result = await datasource.validateQuery(
        { refId: "A", rawSql: "SELECT nope FROM e2e.macros" } as HdxQuery,
        context,
        "req-1"
      );

      expect(result).toEqual({ error: unrecognised });
    });

    it("beautifies a native exception like an HTTP one", async () => {
      const { datasource } = setupDataSourceMock({});
      jest.spyOn(datasource, "postResource").mockResolvedValue({
        error: false,
        data: {
          error:
            "Code: 47. DB::Exception: Unknown expression identifier `nope` in scope SELECT nope FROM e2e.macros",
        },
      });

      const result = await datasource.validateQuery(
        { refId: "A", rawSql: "SELECT nope FROM e2e.macros" } as HdxQuery,
        context,
        "req-1"
      );

      expect(result).toEqual({
        error:
          "Unknown expression identifier `nope` in scope SELECT nope FROM e2e.macros",
      });
    });

    it("passes warnings and skipped results through unchanged", async () => {
      const { datasource } = setupDataSourceMock({});
      const postResource = jest.spyOn(datasource, "postResource");

      postResource.mockResolvedValueOnce({
        error: false,
        data: { warning: "Primary key not filtered" },
      });
      await expect(
        datasource.validateQuery(
          { refId: "A", rawSql: "SELECT 1" } as HdxQuery,
          context,
          "r"
        )
      ).resolves.toEqual({ warning: "Primary key not filtered" });

      postResource.mockResolvedValueOnce({
        error: false,
        data: { skipped: true },
      });
      await expect(
        datasource.validateQuery(
          { refId: "A", rawSql: "SHOW TABLES" } as HdxQuery,
          context,
          "r"
        )
      ).resolves.toEqual({ skipped: true });
    });

    it("rejects when the resource itself fails", async () => {
      const { datasource } = setupDataSourceMock({});
      jest
        .spyOn(datasource, "postResource")
        .mockResolvedValue({ error: true, errorMessage: "bad interval" });

      await expect(
        datasource.validateQuery(
          { refId: "A", rawSql: "SELECT 1" } as HdxQuery,
          context,
          "r"
        )
      ).rejects.toThrow("bad interval");
    });
  });

  describe("estimateQuery", () => {
    const context = {
      range: undefined,
      interval: "30s",
      filters: [{ key: "status", operator: "=", value: "ok" }],
    };
    const query = { refId: "A", rawSql: "SELECT 1", round: "1m" } as HdxQuery;

    it("posts the estimate resource tagged with the estimate source", async () => {
      const { datasource } = setupDataSourceMock({
        customInstanceSettings: {
          ...MockDataSourceInstanceSettings,
          jsonData: {
            ...MockDataSourceInstanceSettings.jsonData,
            querySettings: [
              {
                setting: "hdx_query_admin_comment",
                value: "src=${__hydrolix.app}",
              },
            ],
          },
        },
      });
      const postResource = jest
        .spyOn(datasource, "postResource")
        .mockResolvedValue({
          error: false,
          data: { rows: 1, partitions: 2, bytes: 3 },
        });

      await expect(
        datasource.estimateQuery(query, context, "req-1")
      ).resolves.toEqual({ rows: 1, partitions: 2, bytes: 3 });

      expect(postResource).toHaveBeenCalledWith(
        "estimate",
        {
          data: {
            rawSql: "SELECT 1",
            range: undefined,
            interval: "30s",
            filters: context.filters,
            round: "1m",
            querySettings: [
              {
                setting: "hdx_query_admin_comment",
                value: "src=query-estimate",
              },
            ],
          },
        },
        { requestId: "req-1", showErrorAlert: false }
      );
    });

    it("resolves to undefined when the request is cancelled", async () => {
      const { datasource } = setupDataSourceMock({});
      jest.spyOn(datasource, "postResource").mockRejectedValue({
        type: "cancelled",
        cancelled: true,
        data: null,
        status: -1,
        statusText: "Request was aborted",
      });

      await expect(
        datasource.estimateQuery(query, context, "req-1")
      ).resolves.toBeUndefined();
    });

    it("rejects when the resource reports an error", async () => {
      const { datasource } = setupDataSourceMock({});
      jest
        .spyOn(datasource, "postResource")
        .mockResolvedValue({ error: true, errorMessage: "bad interval" });

      await expect(
        datasource.estimateQuery(query, context, "req-1")
      ).rejects.toThrow("bad interval");
    });
  });

  describe("assistant support surface", () => {
    it("getQueryDisplayText returns the raw SQL", () => {
      const { datasource } = setupDataSourceMock({});
      expect(
        datasource.getQueryDisplayText({ rawSql: "SELECT 1" } as HdxQuery)
      ).toBe("SELECT 1");
    });

    it("getQueryDisplayText returns an empty string when rawSql is unset", () => {
      const { datasource } = setupDataSourceMock({});
      expect(datasource.getQueryDisplayText({} as HdxQuery)).toBe("");
    });

    it("getAst returns the parsed tree from the /ast resource", async () => {
      const { datasource } = setupDataSourceMock({});
      const ast = [{ Select: {} }];
      const postResource = jest
        .spyOn(datasource, "postResource")
        .mockResolvedValue({ error: false, data: ast });

      await expect(datasource.getAst("SELECT 1")).resolves.toBe(ast);
      expect(postResource).toHaveBeenCalledWith("ast", {
        data: { query: "SELECT 1" },
      });
    });

    it("getAst rejects with the backend message on a parse error", async () => {
      const { datasource } = setupDataSourceMock({});
      jest
        .spyOn(datasource, "postResource")
        .mockResolvedValue({ error: true, errorMessage: "syntax error" });

      await expect(datasource.getAst("SELEC")).rejects.toThrow("syntax error");
    });

    it("getAst rejects with a fallback message when the backend gives none", async () => {
      const { datasource } = setupDataSourceMock({});
      jest.spyOn(datasource, "postResource").mockResolvedValue({ error: true });

      await expect(datasource.getAst("SELEC")).rejects.toThrow(
        "Unknown ast parsing error"
      );
    });
  });
});
