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

// On the property's own type: against the whole union TypeScript reports this
// on the declaration, where any other error would satisfy the directive too.
// @ts-expect-error a number setting's default is a number
export const stringDefaultOnNumber: Extract<
  QuerySettingDefinition,
  { type: "number" }
>["default"] = "3";
