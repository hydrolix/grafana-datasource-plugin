// Compile-time checks for QuerySettingDefinition, run by `npm run typecheck`.
// Each assignment must fail to compile; if one starts compiling, the union
// has been loosened and `@ts-expect-error` reports it.
import { QuerySettingDefinition } from "./types";

export const unknownType: QuerySettingDefinition = {
  setting: "hdx_example",
  description: "",
  // @ts-expect-error "bogus" is not a setting type
  type: "bogus",
};

export const minOnText: QuerySettingDefinition = {
  setting: "hdx_example",
  description: "",
  type: "text",
  // @ts-expect-error min belongs to number settings only
  min: 1,
};

// @ts-expect-error a number setting's default is a number
export const stringDefaultOnNumber: QuerySettingDefinition = {
  setting: "hdx_example",
  description: "",
  type: "number",
  default: "3",
};
