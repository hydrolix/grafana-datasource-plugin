import { locationService, logError, TemplateSrv } from "@grafana/runtime";
import { ErrorMessageBeautifier } from "./errorBeautifier";
import { ErrorFixSuggestion, ExposeErrorsOptions } from "../types";
import { matchSolutionTemplate } from "./errorSolution";
import {VariableWithOptions} from "@grafana/data";
import { unusableExposeErrorsFields } from "../defaultConfigs";

export class ErrorExposer {
  constructor(
    private beautifier: ErrorMessageBeautifier,
    private templateSrv: TemplateSrv,
    private settings: Required<ExposeErrorsOptions>
  ) {}

  public async addErrorToVariable(message: string) {
    if (
      !this.settings.enabled ||
      unusableExposeErrorsFields(this.settings).length > 0
    ) {
      return;
    }
    const variable = this.templateSrv
      .getVariables()
      .find(
        (v) => v.name === this.settings.variableName
      ) as VariableWithOptions | undefined;
    // Nothing on the dashboard reads the parameter without the variable;
    // writing it would only put error text into the URL.
    if (!variable) {
      return;
    }

    const json = this.beautifier.parseJson(message);
    if (json) {
      message = json.error;
    }

    const beautifiedMessage = this.beautifier.beautify(message);

    let errors: ErrorFixSuggestion[] = [];
    try {
      errors = JSON.parse(variable.current?.value.toString());
      if (!errors.length) {
        errors = [];
      }
    } catch (e) {
      logError(e instanceof Error ? e : new Error(String(e)), {
        source: "error-exposure",
        variableName: this.settings.variableName,
      });
    }
    let error: ErrorFixSuggestion = {
      time: new Date().toISOString(),
      message: beautifiedMessage || message,
    };

    const suggestion = matchSolutionTemplate(message);
    if (suggestion) {
      error.template = suggestion.name;
      error.groups = suggestion.groups;
    }
    errors.push(error);

    errors
      .sort((a: { time: string }, b: { time: string }) =>
        (a.time || "").localeCompare(b.time || "")
      )
      .reverse();

    errors = errors.filter(
      (e: { time: string }) =>
        new Date().getTime() - new Date(e.time).getTime() <
        this.settings.ttl * 1000
    );
    errors = errors.slice(0, this.settings.maxCount);
    this.setVariable(errors);
  }

  private setVariable(errors: ErrorFixSuggestion[]) {
    const queryParam: { [name: string]: string } = {};
    queryParam[`var-${this.settings.variableName}`] = JSON.stringify(errors);
    locationService.partial(queryParam, true);
  }
}
