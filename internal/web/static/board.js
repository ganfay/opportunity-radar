// Drag and drop for the board, and the scroll position after a change.
// Without it the "Змінити" menu does the same.
"use strict";

// Every change reloads the page: come back to the same place.
const scrollKey = "scroll:" + location.pathname;
const saved = sessionStorage.getItem(scrollKey);
if (saved !== null) {
  sessionStorage.removeItem(scrollKey);
  if (!document.querySelector(".notice")) scrollTo(0, Number(saved));
}
for (const form of document.querySelectorAll("details form")) {
  form.addEventListener("submit", () => sessionStorage.setItem(scrollKey, String(scrollY)));
}

let dragged = null;

for (const card of document.querySelectorAll("article[data-id]")) {
  card.draggable = true;
  card.addEventListener("dragstart", (e) => {
    dragged = card;
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", card.dataset.id);
    card.classList.add("dragged");
  });
  card.addEventListener("dragend", () => {
    dragged = null;
    card.classList.remove("dragged");
    for (const c of document.querySelectorAll(".over")) c.classList.remove("over");
  });
}

for (const column of document.querySelectorAll("section[data-drop]")) {
  const accepts = () => dragged && dragged.parentElement !== column;
  column.addEventListener("dragover", (e) => {
    if (!accepts()) return;
    e.preventDefault();
    column.classList.add("over");
  });
  column.addEventListener("dragleave", (e) => {
    if (!column.contains(e.relatedTarget)) column.classList.remove("over");
  });
  column.addEventListener("drop", (e) => {
    if (!accepts()) return;
    e.preventDefault();
    // The same form the menu uses, so the server answers with the same page.
    const form = dragged.querySelector("form.moves");
    const button = form.querySelector(`button[value="${column.dataset.drop}"]`);
    if (button) form.requestSubmit(button);
  });
}
