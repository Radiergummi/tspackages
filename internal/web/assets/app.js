// Enhancements for the server-rendered pages. Every page works without this
// file: it only adds controls that need a script.

const live = document.getElementById("live");

/** Tells assistive technology what the script just changed. */
export function announce(text) {
  if (!live) return;
  live.textContent = "";
  requestAnimationFrame(() => {
    live.textContent = text;
  });
}

function icon(name) {
  const template = document.getElementById("icon-" + name);
  return template ? template.content.cloneNode(true) : document.createDocumentFragment();
}

// Client variants: a group of labelled blocks becomes a tab list. Choosing a
// label chooses it in every group on the page that has it, and on later
// pages. The choices are remembered newest first, so a choice in one guide
// ("pnpm") outlives a choice in another ("uv").

function chosenLabels() {
  try {
    const labels = JSON.parse(localStorage.getItem("variants"));
    return Array.isArray(labels) ? labels.filter((l) => typeof l === "string") : [];
  } catch {
    return [];
  }
}

function rememberLabel(label) {
  try {
    const labels = [label, ...chosenLabels().filter((l) => l !== label)].slice(0, 20);
    localStorage.setItem("variants", JSON.stringify(labels));
  } catch {
    // Storage is off: the choice lasts for this page only.
  }
}

const groups = [];

function show(group, label) {
  for (const v of group) {
    const on = v.label === label;
    v.tab.setAttribute("aria-selected", String(on));
    v.tab.tabIndex = on ? 0 : -1;
    v.panel.hidden = !on;
  }
}

function selectVariant(label) {
  for (const group of groups) {
    if (group.some((v) => v.label === label)) show(group, label);
  }
}

function buildTabs(container, index) {
  const panels = [...container.querySelectorAll(":scope > [data-variant]")];
  if (panels.length < 2) return;
  const list = document.createElement("div");
  list.className = "tabs";
  list.setAttribute("role", "tablist");
  list.setAttribute("aria-label", "Client");
  const group = panels.map((panel, i) => {
    const label = panel.dataset.variant;
    const tab = document.createElement("button");
    tab.type = "button";
    tab.id = `variant-${index}-${i}-tab`;
    tab.textContent = label;
    tab.setAttribute("role", "tab");
    panel.id = `variant-${index}-${i}`;
    tab.setAttribute("aria-controls", panel.id);
    panel.setAttribute("role", "tabpanel");
    panel.setAttribute("aria-labelledby", tab.id);
    panel.tabIndex = 0;
    // The tab names the block now.
    const heading = panel.querySelector(":scope > h3");
    if (heading) heading.hidden = true;
    list.append(tab);
    return { label, tab, panel };
  });
  const choose = (v) => {
    rememberLabel(v.label);
    selectVariant(v.label);
  };
  group.forEach((v, i) => {
    v.tab.addEventListener("click", () => choose(v));
    v.tab.addEventListener("keydown", (event) => {
      const last = group.length - 1;
      const to = { ArrowRight: i === last ? 0 : i + 1, ArrowLeft: i === 0 ? last : i - 1, Home: 0, End: last }[event.key];
      if (to === undefined) return;
      event.preventDefault();
      choose(group[to]);
      group[to].tab.focus();
    });
  });
  container.prepend(list);
  groups.push(group);
  // Only this group: an earlier group keeps what was chosen for it.
  const remembered = chosenLabels().find((label) => group.some((v) => v.label === label));
  show(group, remembered ?? group[0].label);
}

document.querySelectorAll("[data-variants]").forEach(buildTabs);

// Copy buttons: for everything the server marks with data-copy. The text is
// the element's own, unless the attribute carries a value.

function addCopyButton(target) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = "btn quiet";
  const label = document.createElement("span");
  label.textContent = "Copy";
  button.append(icon("copy"), label);
  let reset;
  // say shows the outcome on the button for a moment and announces it.
  const say = (text, iconName) => {
    button.replaceChildren(icon(iconName), label);
    label.textContent = text;
    announce(text);
    clearTimeout(reset);
    reset = setTimeout(() => {
      button.replaceChildren(icon("copy"), label);
      label.textContent = "Copy";
    }, 1500);
  };
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(target.dataset.copy || target.textContent);
    } catch {
      // The browser refused: say so, or the clipboard's old content gets pasted.
      say("Not copied", "copy");
      return;
    }
    say("Copied", "check");
  });
  if (target.tagName === "PRE") {
    const row = document.createElement("div");
    row.className = "cmd";
    target.before(row);
    row.append(target, button);
  } else {
    target.after(" ", button);
  }
}

if (navigator.clipboard) {
  document.querySelectorAll("[data-copy]").forEach(addCopyButton);
}
