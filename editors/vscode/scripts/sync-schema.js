// Copies crew's team.yaml schema into the extension, so the YAML extension
// (redhat.vscode-yaml) can validate and complete team files. Outside the crew
// repository the committed copy is used as is.
const fs = require("node:fs");
const path = require("node:path");

const src = path.join(__dirname, "..", "..", "..", "internal", "config", "schema.json");
const dst = path.join(__dirname, "..", "schemas", "team.schema.json");
if (fs.existsSync(src)) {
  const text = fs.readFileSync(src, "utf8").replace(/\r\n/g, "\n");
  if (!fs.existsSync(dst) || fs.readFileSync(dst, "utf8") !== text) {
    fs.mkdirSync(path.dirname(dst), { recursive: true });
    fs.writeFileSync(dst, text);
    console.log("schemas/team.schema.json updated");
  }
}
