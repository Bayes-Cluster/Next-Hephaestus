const viewLinks = [...document.querySelectorAll(".segmented [data-view]")];
const views = new Map(viewLinks.map(link => [link.dataset.view, document.getElementById(link.dataset.view)]));

for (const panel of document.querySelectorAll("[data-view-panel]")) views.set(panel.id, panel);

const sheets = [...document.querySelectorAll("[data-sheet]")];

function showView(key) {
  if (sheets.length) {
    for (const sheet of sheets) sheet.hidden = sheet.id !== key;
    document.querySelector(".shell").classList.toggle("has-sheet", sheets.some(sheet => !sheet.hidden));
  }

  if (!views.has(key)) return;

  for (const [id, panel] of views) panel.hidden = id !== key;
  for (const link of viewLinks) {
    link.toggleAttribute("aria-current", link.dataset.view === key);
    if (link.hasAttribute("aria-current")) link.setAttribute("aria-current", "true");
  }
}

function syncView() {
  showView(location.hash.slice(1) || viewLinks[0]?.dataset.view || "list");
}

document.addEventListener("click", event => {
  const control = event.target.closest("[data-theme], [data-open], [data-feedback], [data-view]");
  if (!control) return;

  if (control.hasAttribute("data-theme")) {
    const dark = document.documentElement.classList.toggle("dark");
    try { localStorage.setItem("heph-theme", dark ? "dark" : "light"); } catch {}
  } else if (control.dataset.open) {
    document.getElementById(control.dataset.open)?.showModal();
    control.closest(".reference-menu")?.removeAttribute("open");
  } else if (control.dataset.view) {
    showView(control.dataset.view);
  } else if (control.dataset.feedback) {
    const message = document.createElement("p");
    message.setAttribute("role", "status");
    message.textContent = control.dataset.feedback;
    control.replaceWith(message);
  }
});

window.addEventListener("hashchange", syncView);
syncView();

for (const form of document.querySelectorAll("[data-preview-form]")) {
  form.addEventListener("submit", event => {
    event.preventDefault();
    form.querySelector('[role="status"]').hidden = false;
  });
  form.addEventListener("input", () => {
    form.querySelector('[role="status"]').hidden = true;
  });
}
