// Runs projectChips over the lists of instances in $SF_PARITY_IN and writes "class glyph label|..." of each to $SF_PARITY_OUT.
const fs = require("fs");
module.exports = function (ex) {
  const lists = JSON.parse(fs.readFileSync(process.env.SF_PARITY_IN, "utf8"));
  fs.writeFileSync(process.env.SF_PARITY_OUT, JSON.stringify(lists.map((l) => ex.projectChips(l).map((c) => c.cls + " " + c.glyph + " " + c.label).join("|"))));
};
