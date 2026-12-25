import React from "react";
import { render, screen, fireEvent, within } from "@testing-library/react";
import { ConfigEditor, Props } from "./ConfigEditor";
import "@testing-library/jest-dom";
import fs from "fs";
import { HdxDataSourceOptions } from "types";
import allLabels from "labels";

const pluginJson = JSON.parse(fs.readFileSync("./src/plugin.json", "utf-8"));

jest.mock("@grafana/runtime", () => {
  const original = jest.requireActual("@grafana/runtime");
  return {
    ...original,
    config: {
      buildInfo: { version: "10.0.0" },
      secureSocksDSProxyEnabled: true,
    },
  };
});

function getDefaultProps(overrides: HdxDataSourceOptions) {
  return {
    ...pluginJson,
    options: {
      jsonData: {
        host: "https://domain.com",
        port: 433,
        useDefaultPort: false,
        username: "use",
        ...overrides,
      },
      secureJsonData: { password: "pass" },
      secureJsonFields: { password: true },
    },
  } as Props;
}

describe("ConfigEditor", () => {
  let labels = allLabels.components.config.editor;

  it("new editor", () => {
    render(<ConfigEditor {...getDefaultProps({})} />);
    expect(screen.getByLabelText(labels.host.label)).toBeInTheDocument();
    expect(screen.getByLabelText(labels.username.label)).toBeInTheDocument();
    expect(screen.getByLabelText(labels.password.label)).toBeInTheDocument();
  });

  // The Attribution section lives inside the collapsible "Additional
  // Settings" config section. ConfigSection's collapse button is an
  // IconButton with aria-label "Expand section <title>" (or "Collapse …"
  // when open); click it to reveal the nested fields.
  // @ts-ignore
  function expandAdditionalSettings() {
    fireEvent.click(
        screen.getByLabelText(`Expand section ${labels.additionalSettings.label}`)
    );
  }

  it("resets an invalid default round to '' and clears the error on blur", () => {
    const onOptionsChange = jest.fn();
    const props = getDefaultProps({ defaultRound: "" });
    render(<ConfigEditor {...props} onOptionsChange={onOptionsChange} />);
    expandAdditionalSettings();
    const round = screen
      .getByTestId(labels.defaultRound.testId)
      .querySelector("input")!;
    fireEvent.change(round, { target: { value: "5x" } });
    expect(screen.getByText("invalid duration")).toBeInTheDocument();
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({ defaultRound: "5x" }),
      })
    );
    fireEvent.blur(round);
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({ defaultRound: "" }),
      })
    );
    expect(screen.queryByText("invalid duration")).not.toBeInTheDocument();
  });

  it("keeps a valid default round on blur", () => {
    const onOptionsChange = jest.fn();
    const props = getDefaultProps({ defaultRound: "5m" });
    render(<ConfigEditor {...props} onOptionsChange={onOptionsChange} />);
    expandAdditionalSettings();
    const round = screen
      .getByTestId(labels.defaultRound.testId)
      .querySelector("input")!;
    fireEvent.blur(round);
    expect(onOptionsChange).not.toHaveBeenCalled();
  });

  it("does not backfill jsonData when opening an existing datasource", () => {
    const onOptionsChange = jest.fn();
    render(
      <ConfigEditor {...getDefaultProps({})} onOptionsChange={onOptionsChange} />
    );
    expect(onOptionsChange).not.toHaveBeenCalled();
  });

  it("renders the ad hoc lookback input with the stored value", () => {
    render(
      <ConfigEditor {...getDefaultProps({ adHocTimeRangeLookback: "6h" })} />
    );
    expandAdditionalSettings();
    const lookback = screen.getByLabelText(
      labels.adHocTimeRangeLookback.label
    ) as HTMLInputElement;
    expect(lookback.value).toBe("6h");
    expect(lookback.placeholder).toBe("24h");
    expect(lookbackError()).not.toBeInTheDocument();
  });

  // Scoped to the lookback field: defaultRound shows the same error text.
  function lookbackError() {
    return within(
      screen.getByTestId(labels.adHocTimeRangeLookback.testId)
    ).queryByText("invalid duration");
  }

  it("resets an invalid ad hoc lookback to '' and clears the error on blur", () => {
    const onOptionsChange = jest.fn();
    render(
      <ConfigEditor
        {...getDefaultProps({ adHocTimeRangeLookback: "6h" })}
        onOptionsChange={onOptionsChange}
      />
    );
    expandAdditionalSettings();
    const lookback = screen.getByLabelText(labels.adHocTimeRangeLookback.label);
    fireEvent.change(lookback, { target: { value: "24" } });
    expect(lookbackError()).toBeInTheDocument();
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({ adHocTimeRangeLookback: "24" }),
      })
    );
    fireEvent.blur(lookback);
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({ adHocTimeRangeLookback: "" }),
      })
    );
    expect(lookbackError()).not.toBeInTheDocument();
  });

  it("flags a stored invalid ad hoc lookback and clears it on blur", () => {
    const onOptionsChange = jest.fn();
    render(
      <ConfigEditor
        {...getDefaultProps({ adHocTimeRangeLookback: "abc" })}
        onOptionsChange={onOptionsChange}
      />
    );
    expandAdditionalSettings();
    expect(lookbackError()).toBeInTheDocument();
    fireEvent.blur(screen.getByLabelText(labels.adHocTimeRangeLookback.label));
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({ adHocTimeRangeLookback: "" }),
      })
    );
  });

  it("flags a provisioned numeric ad hoc lookback without crashing and clears it on blur", () => {
    const onOptionsChange = jest.fn();
    render(
      <ConfigEditor
        {...getDefaultProps({ adHocTimeRangeLookback: 86400 as any })}
        onOptionsChange={onOptionsChange}
      />
    );
    expandAdditionalSettings();
    expect(lookbackError()).toBeInTheDocument();
    fireEvent.blur(screen.getByLabelText(labels.adHocTimeRangeLookback.label));
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({ adHocTimeRangeLookback: "" }),
      })
    );
  });

  it("keeps a value corrected before blur", () => {
    const onOptionsChange = jest.fn();
    render(
      <ConfigEditor
        {...getDefaultProps({ adHocTimeRangeLookback: "6h" })}
        onOptionsChange={onOptionsChange}
      />
    );
    expandAdditionalSettings();
    const lookback = screen.getByLabelText(labels.adHocTimeRangeLookback.label);
    fireEvent.change(lookback, { target: { value: "24" } });
    expect(lookbackError()).toBeInTheDocument();
    fireEvent.change(lookback, { target: { value: "12h" } });
    expect(lookbackError()).not.toBeInTheDocument();
    fireEvent.blur(lookback);
    expect(onOptionsChange).toHaveBeenCalledTimes(2);
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({ adHocTimeRangeLookback: "12h" }),
      })
    );
  });

  // Blank is the documented way to get the 24h default, so it is valid.
  it.each([[""], ["   "]])(
    "neither flags nor clears a blank ad hoc lookback (%p)",
    (value) => {
      const onOptionsChange = jest.fn();
      render(
        <ConfigEditor
          {...getDefaultProps({ adHocTimeRangeLookback: "6h" })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      const lookback = screen.getByLabelText(
        labels.adHocTimeRangeLookback.label
      );
      fireEvent.change(lookback, { target: { value } });
      expect(lookbackError()).not.toBeInTheDocument();
      fireEvent.blur(lookback);
      expect(onOptionsChange).toHaveBeenCalledTimes(1);
      expect(onOptionsChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          jsonData: expect.objectContaining({ adHocTimeRangeLookback: value }),
        })
      );
    }
  );

  // Viewing the page must not rewrite a value the runtime accepts, even in a
  // unit the field does not advertise.
  it.each([["6h"], ["7d"]])(
    "keeps a valid ad hoc lookback (%p) on blur",
    (value) => {
      const onOptionsChange = jest.fn();
      render(
        <ConfigEditor
          {...getDefaultProps({ adHocTimeRangeLookback: value })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      expect(lookbackError()).not.toBeInTheDocument();
      fireEvent.blur(
        screen.getByLabelText(labels.adHocTimeRangeLookback.label)
      );
      expect(onOptionsChange).not.toHaveBeenCalled();
    }
  );

  it("writes the ad hoc lookback to jsonData on change", () => {
    const onOptionsChange = jest.fn();
    render(
      <ConfigEditor {...getDefaultProps({})} onOptionsChange={onOptionsChange} />
    );
    expandAdditionalSettings();
    fireEvent.change(
      screen.getByLabelText(labels.adHocTimeRangeLookback.label),
      { target: { value: "12h" } }
    );
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({ adHocTimeRangeLookback: "12h" }),
      })
    );
  });

  it("writes adHocKeysPreferAliases to jsonData on toggle, defaulting off", () => {
    const onOptionsChange = jest.fn();
    render(
      <ConfigEditor {...getDefaultProps({})} onOptionsChange={onOptionsChange} />
    );
    expandAdditionalSettings();
    const toggle = screen.getByLabelText(
      labels.adHocKeysPreferAliases.label
    ) as HTMLInputElement;
    expect(toggle.checked).toBe(false);
    fireEvent.click(toggle);
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({ adHocKeysPreferAliases: true }),
      })
    );
  });

  it("writes scanEstimate.enabled on toggle, keeping the other scanEstimate keys", () => {
    const onOptionsChange = jest.fn();
    render(
      <ConfigEditor
        {...getDefaultProps({ scanEstimate: { partitionsCheapBelow: 50 } })}
        onOptionsChange={onOptionsChange}
      />
    );
    expandAdditionalSettings();
    const toggle = screen.getByLabelText(
      labels.scanEstimate.label
    ) as HTMLInputElement;
    expect(toggle.checked).toBe(false);
    fireEvent.click(toggle);
    expect(onOptionsChange).toHaveBeenLastCalledWith(
      expect.objectContaining({
        jsonData: expect.objectContaining({
          host: "https://domain.com",
          scanEstimate: { partitionsCheapBelow: 50, enabled: true },
        }),
      })
    );
  });

  it("labels the scan estimate toggle as experimental", () => {
    render(<ConfigEditor {...getDefaultProps({})} />);
    expandAdditionalSettings();
    expect(
      screen.getByLabelText("Scan estimate (experimental)")
    ).toBeInTheDocument();
  });

  describe("query settings", () => {
    const querySettingsLabels = allLabels.components.querySettings;
    const maxRows = querySettingsLabels.values.find(
      (v) => v.setting === "hdx_query_max_rows"
    )!;
    const unknown = { setting: "hdx_query_unknown", value: "10" };
    const known = { setting: maxRows.setting, value: "5" };

    it("renders an unknown setting with its value and the warning, without a validation error", () => {
      render(
        <ConfigEditor {...getDefaultProps({ querySettings: [unknown] })} />
      );
      expandAdditionalSettings();
      expect(screen.getByLabelText(unknown.setting)).toHaveValue("10");
      expect(
        screen.getByText(querySettingsLabels.unknownSettingWarning)
      ).toBeInTheDocument();
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });

    it("renders known and unknown settings together", () => {
      render(
        <ConfigEditor
          {...getDefaultProps({ querySettings: [known, unknown] })}
        />
      );
      expandAdditionalSettings();
      expect(screen.getByLabelText(known.setting)).toHaveValue("5");
      expect(screen.getByLabelText(unknown.setting)).toHaveValue("10");
      expect(
        screen.getByText(
          (_, el) => el?.textContent === maxRows.description && el.tagName !== "BODY"
        )
      ).toBeInTheDocument();
      expect(
        screen.getAllByText(querySettingsLabels.unknownSettingWarning)
      ).toHaveLength(1);
    });

    it("writes an edited unknown setting to jsonData", () => {
      const onOptionsChange = jest.fn();
      render(
        <ConfigEditor
          {...getDefaultProps({ querySettings: [known, unknown] })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      fireEvent.change(screen.getByLabelText(unknown.setting), {
        target: { value: "20" },
      });
      expect(onOptionsChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          jsonData: expect.objectContaining({
            querySettings: [known, { setting: unknown.setting, value: "20" }],
          }),
        })
      );
    });

    it("removes an unknown setting and keeps the others", () => {
      const onOptionsChange = jest.fn();
      render(
        <ConfigEditor
          {...getDefaultProps({ querySettings: [known, unknown] })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      fireEvent.click(
        screen.getByLabelText(querySettingsLabels.removeLabel(unknown.setting))
      );
      expect(onOptionsChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          jsonData: expect.objectContaining({ querySettings: [known] }),
        })
      );
    });

    it("shows a validation error for a bad value of a known setting", () => {
      render(
        <ConfigEditor
          {...getDefaultProps({
            querySettings: [{ setting: known.setting, value: "abc" }],
          })}
        />
      );
      expandAdditionalSettings();
      expect(screen.getByRole("alert")).toHaveTextContent(
        "value is not a valid number"
      );
    });

    it.each([
      ["5", "value cannot be less than 10000"],
      ["0", undefined],
      ["20000", undefined],
    ])(
      "checks hdx_query_max_result_bytes = %p against its minimum",
      (value, error) => {
        render(
          <ConfigEditor
            {...getDefaultProps({
              querySettings: [{ setting: "hdx_query_max_result_bytes", value }],
            })}
          />
        );
        expandAdditionalSettings();
        if (error) {
          expect(screen.getByRole("alert")).toHaveTextContent(error);
        } else {
          expect(screen.queryByRole("alert")).not.toBeInTheDocument();
        }
      }
    );

    it.each([
      ["hdx_query_max_rows", "setting value is required"],
      ["hdx_query_pool_name", "setting value is required"],
      ["hdx_http_proxy_ttl", "setting value is required"],
      ["hdx_query_admin_comment", undefined],
      ["hdx_query_timerange_required", undefined],
    ])("checks an empty value of %p against its type", (setting, error) => {
      render(
        <ConfigEditor
          {...getDefaultProps({ querySettings: [{ setting, value: "" }] })}
        />
      );
      expandAdditionalSettings();
      if (error) {
        expect(screen.getByRole("alert")).toHaveTextContent(error);
      } else {
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      }
    });

    it("renders a textarea setting as a textarea", () => {
      render(
        <ConfigEditor
          {...getDefaultProps({
            querySettings: [{ setting: "hdx_query_admin_comment", value: "x" }],
          })}
        />
      );
      expandAdditionalSettings();
      expect(screen.getByLabelText("hdx_query_admin_comment").tagName).toBe(
        "TEXTAREA"
      );
    });

    it.each(["constructor", "toString", "__proto__"])(
      "does not mark an unknown setting named %s invalid",
      (settingName) => {
        render(
          <ConfigEditor
            {...getDefaultProps({
              querySettings: [{ setting: settingName, value: "1" }],
            })}
          />
        );
        expandAdditionalSettings();
        expect(
          screen.getByLabelText(settingName, { selector: "input" })
        ).toHaveValue("1");
        // Exact match: a known setting's label gets the required marker (" *").
        expect(screen.getByText(settingName)).toBeInTheDocument();
        expect(
          screen.getByText(querySettingsLabels.unknownSettingWarning)
        ).toBeInTheDocument();
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      }
    );

    it.each([
      ["1", "Yes"],
      [1, "Yes"],
      [true, "Yes"],
      ["true", "Yes"],
      ["0", "No"],
      [0, "No"],
      [false, "No"],
    ])("shows a boolean setting stored as %p as %s", (value, shown) => {
      render(
        <ConfigEditor
          {...getDefaultProps({
            querySettings: [
              { setting: "hdx_query_timerange_required", value },
            ] as any,
          })}
        />
      );
      expandAdditionalSettings();
      expect(screen.getByText(shown)).toBeInTheDocument();
    });

    it.each([
      ["a non-array", { hdx_query_unknown: "10" }],
      ["entries that are not objects", [null, "junk", unknown]],
      ["an entry whose name is an object", [{ setting: { name: "x" } }]],
    ])("renders when querySettings holds %s", (_, stored) => {
      render(
        <ConfigEditor
          {...getDefaultProps({ querySettings: stored as any })}
        />
      );
      expandAdditionalSettings();
      expect(
        screen.getByText(querySettingsLabels.label)
      ).toBeInTheDocument();
    });

    it("drops the entries that are not objects on the first edit", () => {
      const onOptionsChange = jest.fn();
      render(
        <ConfigEditor
          {...getDefaultProps({ querySettings: [null, unknown] as any })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      fireEvent.change(screen.getByLabelText(unknown.setting), {
        target: { value: "20" },
      });
      expect(onOptionsChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          jsonData: expect.objectContaining({
            querySettings: [{ setting: unknown.setting, value: "20" }],
          }),
        })
      );
    });

    it.each([
      ["an unknown", unknown.setting],
      ["a known", known.setting],
    ])("removes %s setting left empty on blur", (_, setting) => {
      const onOptionsChange = jest.fn();
      const other = { setting: "hdx_query_other", value: "1" };
      render(
        <ConfigEditor
          {...getDefaultProps({
            querySettings: [{ setting, value: "" }, other],
          })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      fireEvent.blur(screen.getByLabelText(setting));
      expect(onOptionsChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          jsonData: expect.objectContaining({ querySettings: [other] }),
        })
      );
    });

    it("keeps a setting with a value on blur", () => {
      const onOptionsChange = jest.fn();
      render(
        <ConfigEditor
          {...getDefaultProps({ querySettings: [unknown] })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      fireEvent.blur(screen.getByLabelText(unknown.setting));
      expect(onOptionsChange).not.toHaveBeenCalled();
    });

    it("removes only the clicked row when two entries share a name", () => {
      const onOptionsChange = jest.fn();
      const first = { setting: unknown.setting, value: "1" };
      const second = { setting: unknown.setting, value: "2" };
      render(
        <ConfigEditor
          {...getDefaultProps({ querySettings: [first, second] })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      fireEvent.click(
        screen.getAllByLabelText(
          querySettingsLabels.removeLabel(unknown.setting)
        )[1]
      );
      expect(onOptionsChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          jsonData: expect.objectContaining({ querySettings: [first] }),
        })
      );
    });

    it("edits only the changed row when two entries share a name", () => {
      const onOptionsChange = jest.fn();
      const first = { setting: unknown.setting, value: "1" };
      const second = { setting: unknown.setting, value: "2" };
      render(
        <ConfigEditor
          {...getDefaultProps({ querySettings: [first, second] })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      fireEvent.change(screen.getAllByLabelText(unknown.setting)[1], {
        target: { value: "3" },
      });
      expect(onOptionsChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          jsonData: expect.objectContaining({
            querySettings: [first, { setting: unknown.setting, value: "3" }],
          }),
        })
      );
    });
  });

  describe("error exposure", () => {
    const enabledSwitch = () =>
      screen
        .getByTestId(labels.exposeErrorsEnabled.testId)
        .querySelector("input")!;

    it("shows the runtime defaults when exposeErrors is not stored, without writing", () => {
      const onOptionsChange = jest.fn();
      render(
        <ConfigEditor {...getDefaultProps({})} onOptionsChange={onOptionsChange} />
      );
      expandAdditionalSettings();
      expect(enabledSwitch()).toBeChecked();
      expect(
        screen.getByLabelText(labels.exposeErrorsVariableName.label)
      ).toHaveValue("hdx_query_errors");
      expect(screen.getByLabelText(labels.exposeErrorsMaxCount.label)).toHaveValue(5);
      expect(screen.getByLabelText(labels.exposeErrorsTtl.label)).toHaveValue(300);
      expect(onOptionsChange).not.toHaveBeenCalled();
    });

    it("writes the complete block when turned off", () => {
      const onOptionsChange = jest.fn();
      render(
        <ConfigEditor {...getDefaultProps({})} onOptionsChange={onOptionsChange} />
      );
      expandAdditionalSettings();
      fireEvent.click(enabledSwitch());
      expect(onOptionsChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          jsonData: expect.objectContaining({
            exposeErrors: {
              enabled: false,
              variableName: "hdx_query_errors",
              maxCount: 5,
              ttl: 300,
            },
          }),
        })
      );
    });

    it("fills the missing keys of a partial block when a field is edited", () => {
      const onOptionsChange = jest.fn();
      render(
        <ConfigEditor
          {...getDefaultProps({ exposeErrors: { enabled: true } })}
          onOptionsChange={onOptionsChange}
        />
      );
      expandAdditionalSettings();
      fireEvent.change(screen.getByLabelText(labels.exposeErrorsTtl.label), {
        target: { value: "60" },
      });
      expect(onOptionsChange).toHaveBeenLastCalledWith(
        expect.objectContaining({
          jsonData: expect.objectContaining({
            exposeErrors: {
              enabled: true,
              variableName: "hdx_query_errors",
              maxCount: 5,
              ttl: 60,
            },
          }),
        })
      );
    });

    it("keeps a stored off block off with its fields hidden", () => {
      render(
        <ConfigEditor
          {...getDefaultProps({
            exposeErrors: {
              enabled: false,
              variableName: "hdx_query_errors",
              maxCount: 5,
              ttl: 300,
            },
          })}
        />
      );
      expandAdditionalSettings();
      expect(enabledSwitch()).not.toBeChecked();
      expect(
        screen.queryByLabelText(labels.exposeErrorsVariableName.label)
      ).not.toBeInTheDocument();
      expect(
        screen.queryByLabelText(labels.exposeErrorsMaxCount.label)
      ).not.toBeInTheDocument();
      expect(
        screen.queryByLabelText(labels.exposeErrorsTtl.label)
      ).not.toBeInTheDocument();
    });

    it("shows the values of a stored custom block", () => {
      render(
        <ConfigEditor
          {...getDefaultProps({
            exposeErrors: {
              enabled: true,
              variableName: "my_errs",
              maxCount: 2,
              ttl: 60,
            },
          })}
        />
      );
      expandAdditionalSettings();
      expect(
        screen.getByLabelText(labels.exposeErrorsVariableName.label)
      ).toHaveValue("my_errs");
      expect(screen.getByLabelText(labels.exposeErrorsMaxCount.label)).toHaveValue(2);
      expect(screen.getByLabelText(labels.exposeErrorsTtl.label)).toHaveValue(60);
    });

    it("marks no field when the settings are usable", () => {
      render(<ConfigEditor {...getDefaultProps({})} />);
      expandAdditionalSettings();
      for (const error of [
        labels.exposeErrorsVariableName.error,
        labels.exposeErrorsMaxCount.error,
        labels.exposeErrorsTtl.error,
      ]) {
        expect(screen.queryByText(error)).not.toBeInTheDocument();
      }
    });

    it("marks only the unusable field and keeps the switch on", () => {
      render(
        <ConfigEditor {...getDefaultProps({ exposeErrors: { maxCount: 0 } })} />
      );
      expandAdditionalSettings();
      expect(enabledSwitch()).toBeChecked();
      expect(
        screen.getByText(labels.exposeErrorsMaxCount.error)
      ).toBeInTheDocument();
      expect(
        screen.queryByText(labels.exposeErrorsVariableName.error)
      ).not.toBeInTheDocument();
      expect(
        screen.queryByText(labels.exposeErrorsTtl.error)
      ).not.toBeInTheDocument();
    });

    it("keeps a cleared field empty and marks it", () => {
      const onOptionsChange = jest.fn();
      const props = getDefaultProps({});
      const { rerender } = render(
        <ConfigEditor {...props} onOptionsChange={onOptionsChange} />
      );
      expandAdditionalSettings();
      fireEvent.change(screen.getByLabelText(labels.exposeErrorsMaxCount.label), {
        target: { value: "" },
      });
      rerender(
        <ConfigEditor
          {...props}
          options={onOptionsChange.mock.lastCall![0]}
          onOptionsChange={onOptionsChange}
        />
      );
      expect(
        screen.getByLabelText(labels.exposeErrorsMaxCount.label)
      ).toHaveValue(null);
      expect(
        screen.getByText(labels.exposeErrorsMaxCount.error)
      ).toBeInTheDocument();
    });
  });

  // it('port input is enabled', () => {
  //     let component = render(<ConfigEditor {...getDefaultProps({})} />);
  //     expect(component.container.querySelector('#config-editor-port')?.getAttribute("disabled")).toBeNull();
  // });
  //
  // it('port input is disabled', () => {
  //     let component = render(<ConfigEditor {...getDefaultProps({})} />);
  //     expect(component.container.querySelector('#config-editor-port')?.getAttribute("disabled")).toBe("");
  // });
});
