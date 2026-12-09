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

// Dates: the server writes a phrase ("3 days ago"); the exact time in the
// reader's own zone goes into the title.

function localDates(root) {
  for (const el of root.querySelectorAll("time[datetime]")) {
    const date = new Date(el.dateTime);
    if (!Number.isNaN(date.getTime())) {
      el.title = date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
    }
  }
}

localDates(document);

// Search while typing: the result region of the page is replaced with the
// server's result list. Clearing the field brings the page back.

function liveSearch(form, results) {
  const input = form.elements.q;
  const eco = form.elements.eco;
  const original = [...results.childNodes];
  const address = location.href;
  let timer;
  let request;
  const run = async () => {
    request?.abort();
    if (input.value.trim() === "") {
      results.replaceChildren(...original);
      history.replaceState(null, "", address);
      return;
    }
    const params = new URLSearchParams({ q: input.value });
    if (eco?.value) params.set("eco", eco.value);
    request = new AbortController();
    let text;
    try {
      const response = await fetch(`/search?${params}&fragment=1`, { signal: request.signal });
      if (!response.ok) {
        // The results on the page belong to an earlier search: say so. The
        // form still submits and shows the server's own answer.
        announce("Search failed. Press Enter to try again.");
        return;
      }
      text = await response.text();
    } catch {
      return; // superseded by a newer search, or offline: the form still submits
    }
    const page = new DOMParser().parseFromString(text, "text/html");
    results.replaceChildren(...page.body.childNodes);
    localDates(results);
    history.replaceState(null, "", `/search?${params}`);
    announce(results.querySelector("#count")?.textContent ?? "");
  };
  input.addEventListener("input", () => {
    clearTimeout(timer);
    timer = setTimeout(run, 150);
  });
}

const searchForm = document.querySelector("form.search");
const resultRegion = document.getElementById("results");
if (searchForm && resultRegion) {
  liveSearch(searchForm, resultRegion);
}

// "/" puts the cursor in the search field.
document.addEventListener("keydown", (event) => {
  if (event.key !== "/" || event.ctrlKey || event.metaKey || event.altKey || !searchForm) return;
  const el = event.target;
  if (el instanceof HTMLElement && (el.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(el.tagName))) return;
  event.preventDefault();
  searchForm.elements.q.focus();
});

// A long list of versions gets a field that narrows it.

function versionFilter(list) {
  const rows = [...list.children];
  if (rows.length < 10) return;
  const label = document.createElement("label");
  label.className = "narrow";
  label.textContent = "Filter versions ";
  const input = document.createElement("input");
  input.type = "search";
  input.autocomplete = "off";
  label.append(input);
  list.before(label);
  input.addEventListener("input", () => {
    const wanted = input.value.trim().toLowerCase();
    let shown = 0;
    for (const row of rows) {
      const match = row.querySelector("a").textContent.toLowerCase().includes(wanted);
      row.hidden = !match;
      if (match) shown++;
    }
    announce(shown === 1 ? "1 version shown" : `${shown} versions shown`);
  });
}

document.querySelectorAll("ul.versions.all").forEach(versionFilter);
