(() => {
  const viewTitles = { overview: "Overview", nodes: "Nodes", domains: "Domains", addresses: "IP addresses" };
  const views = document.querySelectorAll("[data-view]");
  const nav = document.querySelectorAll("[data-nav]");
  const viewTitle = document.querySelector("[data-view-title]");

  function updateView() {
    const requested = location.hash.slice(1) || document.body.dataset.initialView;
    const view = Object.hasOwn(viewTitles, requested) ? requested : "overview";
    for (const section of views) section.hidden = !section.dataset.view.split(" ").includes(view);
    for (const link of nav) {
      if (link.dataset.nav === view) link.setAttribute("aria-current", "page");
      else link.removeAttribute("aria-current");
    }
    viewTitle.textContent = viewTitles[view];
  }

  updateView();
  addEventListener("popstate", updateView);
  addEventListener("hashchange", () => {
    updateView();
    window.scrollTo(0, 0);
  });

  for (const filters of document.querySelectorAll("[data-filter]")) {
    const panel = filters.closest(".panel");
    const rows = [...panel.querySelectorAll("[data-row]")];
    const search = filters.querySelector("[data-search]");
    const status = filters.querySelector("[data-status-filter]");
    const noMatches = panel.querySelector("[data-filter-empty]");
    const filterRows = () => {
      const term = search.value.trim().toLowerCase();
      let matches = 0;
      for (const row of rows) {
        row.hidden = !(row.dataset.label.toLowerCase().includes(term) && (!status?.value || row.dataset.status === status.value));
        if (!row.hidden) matches++;
      }
      noMatches.hidden = matches > 0 || (!term && !status?.value);
    };
    search.addEventListener("input", filterRows);
    status?.addEventListener("change", filterRows);
  }

  const closeMenus = (except) => {
    for (const menu of document.querySelectorAll(".menu[open]")) {
      if (menu !== except) menu.open = false;
    }
  };

  let lastOpener;
  function showDialog(dialog, opener) {
    lastOpener = opener?.closest(".menu")?.querySelector("summary") ?? opener;
    closeMenus();
    dialog.showModal();
  }

  for (const dialog of document.querySelectorAll("dialog")) {
    dialog.addEventListener("close", () => {
      lastOpener?.focus();
      lastOpener = undefined;
    });
    dialog.addEventListener("click", (event) => {
      if (event.target !== dialog) return;
      const bounds = dialog.getBoundingClientRect();
      if (event.clientX < bounds.left || event.clientX > bounds.right || event.clientY < bounds.top || event.clientY > bounds.bottom) dialog.close();
    });
  }

  document.addEventListener("click", (event) => {
    const viewLink = event.target.closest('a[href^="#"]');
    if (viewLink && Object.hasOwn(viewTitles, viewLink.hash.slice(1)) &&
        !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
      event.preventDefault();
      if (location.hash !== viewLink.hash) history.pushState(null, "", viewLink.hash);
      updateView();
      closeMenus();
      window.scrollTo(0, 0);
      return;
    }
    const opener = event.target.closest("[data-open-dialog]");
    if (opener) {
      const dialog = document.getElementById(opener.dataset.openDialog);
      if (dialog.id === "domain-dialog") {
        const name = dialog.querySelector("[name=value]");
        const minutes = dialog.querySelector("[name=minutes]");
        const editing = Boolean(opener.dataset.domain);
        name.value = opener.dataset.domain || "";
        name.readOnly = editing;
        minutes.value = opener.dataset.minutes || minutes.defaultValue;
        dialog.querySelector("[data-domain-title]").textContent = editing ? "Edit check interval" : "Add domain";
        showDialog(dialog, opener);
        (editing ? minutes : name).focus();
      } else {
        dialog.querySelector("form").reset();
        showDialog(dialog, opener);
      }
    } else {
      closeMenus(event.target.closest(".menu"));
    }
    event.target.closest("[data-close-dialog]")?.closest("dialog")?.close();
  });

  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape") closeMenus();
  });

  const confirmDialog = document.getElementById("confirm-dialog");
  let pendingSubmission;
  document.addEventListener("submit", (event) => {
    const button = event.submitter;
    if (!button?.dataset.confirm) return;
    if (pendingSubmission?.approved && pendingSubmission.button === button) return;
    event.preventDefault();
    pendingSubmission = { button, form: event.target };
    confirmDialog.returnValue = "";
    confirmDialog.querySelector("#confirm-title").textContent = button.dataset.confirm;
    confirmDialog.querySelector("#confirm-detail").textContent = button.dataset.detail;
    confirmDialog.querySelector("#confirm-target").textContent = event.target.elements.namedItem("value").value;
    showDialog(confirmDialog, button);
  });
  confirmDialog.addEventListener("close", () => {
    if (confirmDialog.returnValue === "confirm" && pendingSubmission) {
      pendingSubmission.approved = true;
      pendingSubmission.form.requestSubmit(pendingSubmission.button);
    }
    pendingSubmission = undefined;
  });

  const keyDialog = document.querySelector("[data-open-on-load]");
  if (keyDialog) {
    showDialog(keyDialog);
    const status = keyDialog.querySelector("[data-copy-status]");
    for (const button of keyDialog.querySelectorAll("[data-copy-field]")) {
      button.addEventListener("click", async () => {
        const field = document.getElementById(button.dataset.copyField);
        try {
          await navigator.clipboard.writeText(field.value);
          status.textContent = "Copied.";
        } catch {
          field.select();
          status.textContent = "Text selected. Use your device’s copy shortcut.";
        }
      });
    }
  }
})();
