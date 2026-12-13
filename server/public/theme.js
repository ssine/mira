try {
  document.documentElement.dataset.motion = localStorage.getItem("mira.motion") === "reduced" ? "reduced" : "auto";
  document.documentElement.dataset.usage = localStorage.getItem("mira.usage") === "show" ? "show" : "compact";
  document.documentElement.dataset.theme = localStorage.getItem("mira.theme") === "dark" ? "dark" : "light";
} catch {
  document.documentElement.dataset.theme = "light";
}
document.querySelector('meta[name="theme-color"]').content = document.documentElement.dataset.theme === "dark" ? "#211a2d" : "#fcfdfd";
