for (const [selector, query] of [[".pages", "(min-width: 861px)"], [".toc", "(min-width: 1180px)"]]) {
  const box = document.querySelector(selector);
  if (!box) continue;
  const wide = matchMedia(query);
  const follow = () => (box.open = wide.matches);
  wide.addEventListener("change", follow);
  follow();
}

for (const pre of document.querySelectorAll("pre.shell, .language-sh pre, .language-yaml pre")) {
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

for (const table of document.querySelectorAll(".docs table, .kinds")) {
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
