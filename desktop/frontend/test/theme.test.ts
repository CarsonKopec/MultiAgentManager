import { test } from "node:test";
import assert from "node:assert/strict";

import { resolveTheme } from "../src/theme";

test("older settings, unknown themes and System follow the OS", () => {
  for (const choice of [undefined, null, "unknown", "System"]) {
    assert.equal(resolveTheme(choice, true), "Daylight");
    assert.equal(resolveTheme(choice, false), "Dusk");
  }
});

test("explicit palettes stay selected when the OS changes appearance", () => {
  for (const name of ["Dusk", "Glacier", "Ember", "Graphite", "Daylight"]) {
    assert.equal(resolveTheme(name, true), name);
    assert.equal(resolveTheme(name, false), name);
  }
});
