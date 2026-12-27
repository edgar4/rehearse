const pages = document.querySelector(".pages");
if (pages && matchMedia("(max-width: 860px)").matches) pages.open = false;

for (const pre of document.querySelectorAll("pre.shell, .language-sh pre, .language-yaml pre")) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = "copy";
  button.textContent = "Copy";
  button.onclick = async () => {
    try {
      await navigator.clipboard.writeText(pre.querySelector("code").textContent.trim());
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
