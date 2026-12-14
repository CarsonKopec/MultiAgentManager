// Small, still illustrations for the project header. All geometry is local.
import { fill, h, icon } from "./ui";

const scenes = ["Signal Ridge", "Moonlit Pines", "Outer Orbit"] as const;
type Scene = typeof scenes[number];

function svg<K extends keyof SVGElementTagNameMap>(tag: K, attrs: Record<string, string | number>) {
  const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, String(value));
  return node;
}

function path(d: string, fill: string, stroke = "none", width = 1) {
  return svg("path", { d, fill, stroke, "stroke-width": width, "stroke-linejoin": "round", "stroke-linecap": "round" });
}

const ground = "var(--bg)";
const sky = "var(--sky)";
const ink = "var(--terrain)";
const light = "var(--sun)";

function stars() {
  const group = svg("g", { fill: "var(--fg)" });
  // A fixed pattern keeps the sky stable across redraws.
  for (let i = 1; i <= 50; i++) {
    group.append(svg("circle", { cx: 76 + (i * 149) % 400, cy: 5 + (i * i * 79) % 91, r: i % 6 ? .75 : 1.3, opacity: .25 + (i % 4) * .14 }));
  }
  for (const [x, y, size] of [[193, 29, 4], [240, 54, 2.5], [369, 16, 3], [456, 62, 3.5], [142, 59, 2.5]] as const) {
    const star = path("M0-1Q.08-.08 1 0Q.08.08 0 1Q-.08.08-1 0Q-.08-.08 0-1", sky);
    star.setAttribute("transform", `translate(${x} ${y}) scale(${size})`);
    group.append(star);
  }
  return group;
}

function planet(scene: Scene) {
  const body = svg("g", { transform: "translate(301 56)" });
  if (scene === "Moonlit Pines") {
    body.append(path("M8-34A35 35 0 1 0 34 11A31 31 0 0 1 8-34", sky));
  } else if (scene === "Outer Orbit") {
    const ring = { cx: 0, cy: 0, rx: 76, ry: 13, stroke: sky, fill: "none", "stroke-width": 2 };
    body.setAttribute("transform", "translate(306 55) rotate(-18)");
    body.append(svg("ellipse", ring), svg("circle", { r: 36, fill: ink }),
      path("M-36 0A36 36 0 0 1 36 0Q0 13-36 0", sky),
      path("M-36-1Q0 10 36-1M-34-11Q0-3 34-11", "none", ground, 1.5),
      path("M-76 0A76 13 0 0 0 76 0", "none", ground, 10),
      path("M-76 0A76 13 0 0 0 76 0", "none", sky, 4),
      path("M-88-1A88 19 0 0 0 88-1", "none", sky, 1),
      svg("circle", { cx: 64, cy: -20, r: 5, fill: light }));
  } else {
    body.append(svg("circle", { r: 48, stroke: sky, "stroke-dasharray": "1 6", fill: "none", opacity: .6 }));
    for (let i = 0; i < 19; i++) {
      const y = (i - 9) * 4;
      const half = Math.sqrt(37 ** 2 - y ** 2);
      const stripe = `color-mix(in srgb, var(--sunset) ${i * 100 / 18}%, ${sky})`;
      body.append(svg("rect", { x: -half, y, width: 2 * half, height: 4 - i * .15, fill: stripe }));
    }
  }
  return body;
}

// Occlude distant grid lines with successively closer ridges.
function terrain() {
  const group = svg("g", { fill: ground, stroke: ink, "stroke-width": .8 });
  let previous: string[] = [];
  for (let z = 0; z <= 15; z++) {
    const points = Array.from({ length: 65 }, (_, i) => {
      const x = 240 + (i - 32) * (8 + z * .42);
      const ridge = (center: number, width: number) => Math.exp(-(((x - center) / width) ** 2));
      const height = 57 * ridge(187 - z * 5, 62) + 43 * ridge(405 + z * 3, 60) + 17 * ridge(302, 36);
      const noise = 5 * Math.sin(i * .56 + z * .36) + 3 * Math.cos(i * 1.7 - z * .43);
      const y = 108 + z * 2.6 - (height + noise) * (1 - z / 17);
      return x.toFixed(1) + "," + y.toFixed(1);
    });
    const lines = previous.map((p, i) => "M" + p + "L" + points[i]).join("");
    group.append(svg("path", { d: "M" + points.join("L") + "V160H-300Z" + lines, "stroke-opacity": .8 - z * .028 }));
    previous = points;
  }
  return group;
}

function station() {
  const group = svg("g", {});
  group.append(
    path("M295 146L343 120 371 116 392 105 413 108 436 96 462 104 484 98V146Z", ground, ink),
    path("M386 110L399 79 414 108M393 97H408M389 105L407 96", "none", ink, 3),
    path("M397 78L383 48 380 84M383 48L419 53", "none", sky, 1.5),
    path("M370 93Q415 109 421 46Z", ground, sky, 2),
    path("M370 93Q390 87 421 46M391 96Q408 87 418 58", "none", ink, 1.3),
    svg("circle", { cx: 383, cy: 48, r: 3, fill: light }),
    path("M373 48Q373 39 383 38M366 48Q366 32 383 31", "none", sky, 1.5),
    path("M431 99V85H461V104M447 85V62", ground, ink, 2),
    path("M437 91H441M446 91H450M455 91H457", "none", light, 3),
    svg("circle", { cx: 447, cy: 61, r: 2.4, fill: light }),
  );
  return group;
}

function forest() {
  const group = svg("g", {});
  const pines = [
    [124, 118, .52], [137, 114, .34], [154, 112, .7], [169, 108, .5],
    [183, 108, .76], [197, 107, .62], [213, 109, .88], [234, 113, 1.25],
    [253, 116, .72], [267, 118, 1], [285, 120, .56], [302, 121, .68],
    [318, 120, .46], [331, 118, .67], [402, 109, .55], [417, 106, .84],
    [430, 104, .6], [451, 100, 1.16], [469, 98, .85], [481, 99, .65],
  ] as const;
  for (const [x, y, scale] of pines) {
    const tree = path("M0-53L-8-31H-5L-12-15H-7L-16 0H16L7-15H12L5-31H8Z", ground, ink);
    tree.setAttribute("transform", `translate(${x} ${y}) scale(${scale})`);
    group.append(tree);
  }
  group.append(path("M26 145Q152 88 252 110T484 88V146H26Z", ground, ink),
    path("M348 116V91L368 76 390 91V111Z", ground, ink, 2),
    path("M342 94L368 73 395 94M382 82V70", "none", sky, 2),
    path("M382 64C393 58 374 56 391 49M368 114C370 122 342 120 350 128S358 137 324 145", "none", ink),
    path("M355 93H362V101H355ZM375 93H382V101H375Z", light));
  return group;
}

export function landscape(scene: Scene = scenes[0]): SVGSVGElement {
  const panel = svg("svg", { viewBox: "0 0 480 144", class: "landscape", "aria-hidden": "true", preserveAspectRatio: "xMaxYMax meet" });
  panel.style.setProperty("--sky", scene === "Moonlit Pines" ? "var(--accent-text)" : scene === "Outer Orbit" ? "var(--purple)" : light);
  panel.append(stars(), planet(scene),
    path("M42 121L126 89 207 95 233 68 243 70 259 56 284 84 301 77 326 92 354 62 419 94 480 70V144H42Z", "var(--distant)", ink),
    terrain());
  if (scene === "Signal Ridge") panel.append(station());
  if (scene === "Moonlit Pines") panel.append(forest());
  return panel;
}

export function scenePicker(saved: unknown, onChange: (scene: Scene) => void): HTMLButtonElement {
  const button = h("button", { class: "scene-picker", type: "button" });
  let scene: Scene = scenes.find((name) => name === saved) ?? scenes[0];
  function draw() {
    const label = `Change scenery · ${scene}`;
    button.title = label;
    button.setAttribute("aria-label", label);
    fill(button, landscape(scene), icon("scenery", "icon small"));
  }
  button.addEventListener("click", () => {
    scene = scenes[(scenes.indexOf(scene) + 1) % scenes.length]!;
    draw();
    onChange(scene);
  });
  draw();
  return button;
}
