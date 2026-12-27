for (const [selector, query] of [[".pages", "(min-width: 861px)"], [".toc", "(min-width: 1180px)"]]) {
  const box = document.querySelector(selector);
  if (!box) continue;
  const wide = matchMedia(query);
  const follow = () => (box.open = wide.matches);
  wide.addEventListener("change", follow);
  follow();
}

const themes = document.querySelector(".theme");
const night = matchMedia("(prefers-color-scheme: dark)");
const isDark = () => (document.documentElement.dataset.theme ? document.documentElement.dataset.theme === "dark" : night.matches);
const label = () => {
  themes.setAttribute("aria-label", isDark() ? "Switch to light mode" : "Switch to dark mode");
  if (document.documentElement.dataset.theme) {
    for (const meta of document.querySelectorAll("meta[name=theme-color]")) meta.content = getComputedStyle(document.querySelector("header")).backgroundColor;
  }
};
themes.onclick = () => {
  document.documentElement.dataset.theme = isDark() ? "light" : "dark";
  try {
    localStorage.setItem("theme", document.documentElement.dataset.theme);
  } catch {}
  label();
};
night.addEventListener("change", label);
label();
themes.hidden = false;

for (const code of document.querySelectorAll("code.language-sh, .language-sh code")) {
  code.innerHTML = code.innerHTML.replace(/^([a-z][\w-]*)(?= )/gm, '<span class="nf">$1</span>');
}

for (const pre of document.querySelectorAll("pre:has(> code.language-sh), .language-sh pre, .language-yaml pre")) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = "copy";
  button.textContent = "Copy";
  button.setAttribute("aria-live", "polite");
  button.onclick = async () => {
    try {
      await navigator.clipboard.writeText(pre.querySelector("code").textContent.trimEnd());
      button.textContent = "Copied";
    } catch {
      button.textContent = "Not copied";
    }
    setTimeout(() => (button.textContent = "Copy"), 1500);
  };
  const box = document.createElement("div");
  box.className = "copyable";
  pre.replaceWith(box);
  box.append(pre, button);
}

for (const pre of document.querySelectorAll("pre")) {
  if (pre.scrollWidth > pre.clientWidth) pre.tabIndex = 0;
}

for (const table of document.querySelectorAll(".docs table")) {
  const names = [...table.querySelectorAll("thead th")].map((th) => th.textContent);
  for (const row of table.querySelectorAll("tbody tr")) {
    [...row.cells].forEach((cell, i) => i && cell.textContent && (cell.dataset.name = names[i]));
  }
}

const toc = document.querySelector(".toc");
const heads = document.querySelectorAll(".docs main h2[id]");
if (toc && heads.length > 1) {
  for (const h of heads) {
    const a = document.createElement("a");
    a.href = "#" + h.id;
    a.textContent = h.textContent;
    const li = document.createElement("li");
    li.append(a);
    toc.querySelector("ul").append(li);
  }
  toc.hidden = false;
}
