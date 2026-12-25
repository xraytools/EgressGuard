(() => {
  const storageKey = "egressguard-theme";
  const root = document.documentElement;
  let theme = "system";

  try {
    const savedTheme = localStorage.getItem(storageKey);
    if (savedTheme === "light" || savedTheme === "dark") theme = savedTheme;
  } catch {
    // The controls still work when browser storage is unavailable.
  }

  function applyTheme(selection) {
    if (selection === "system") {
      delete root.dataset.theme;
    } else {
      root.dataset.theme = selection;
    }
  }

  applyTheme(theme);
  document.addEventListener("DOMContentLoaded", () => {
    const pickers = [...document.querySelectorAll("[data-theme-picker]")];
    const selects = pickers.map((picker) => {
      picker.hidden = false;
      return picker.querySelector("select");
    });
    for (const select of selects) {
      select.value = theme;
      select.addEventListener("change", () => {
        theme = select.value;
        applyTheme(theme);
        for (const other of selects) other.value = theme;
        try {
          if (theme === "system") {
            localStorage.removeItem(storageKey);
          } else {
            localStorage.setItem(storageKey, theme);
          }
        } catch {
          // Keep the selected theme for this page.
        }
      });
    }
  });
})();
