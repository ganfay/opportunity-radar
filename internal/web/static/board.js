// Drag and drop for the board, and keeping the place on the page after a change.
// Without JavaScript the "Змінити" menu does the same.
"use strict";

const board = document.querySelector(".board");
const toast = document.querySelector(".toast");
const placeKey = "place:" + location.pathname;

// The query only carries the notice: a reload or a bookmark must not show it again.
if (location.search) history.replaceState(null, "", location.pathname);

const saved = JSON.parse(sessionStorage.getItem(placeKey) || "null");
sessionStorage.removeItem(placeKey);
if (saved && toast) {
  const card = document.querySelector(`article[data-id="${Number(saved.card)}"]`);
  (card ? card.querySelector("summary") : toast).focus({ preventScroll: true });
  if (board) board.scrollLeft = saved.x;
  scrollTo(0, saved.y);
}

let sending = false;
addEventListener("pageshow", () => { sending = false; });
for (const form of document.querySelectorAll('form[action^="/cards/"]')) {
  form.addEventListener("submit", (e) => {
    if (sending) { // a double click must not send twice
      e.preventDefault();
      return;
    }
    sending = true;
    setTimeout(() => { sending = false; }, 5000); // the request was stopped (Esc): allow another try
    const card = form.action.match(/\/cards\/(\d+)\//)[1];
    sessionStorage.setItem(placeKey, JSON.stringify({ card, y: scrollY, x: board ? board.scrollLeft : 0 }));
  });
}

let dragged = null;

for (const card of document.querySelectorAll(".board article")) {
  const menu = card.querySelector("details");
  card.draggable = !menu.open;
  // With the menu open, the mouse must be able to select text in the reason field.
  menu.addEventListener("toggle", () => { card.draggable = !menu.open; });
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
  // The button of the card's own menu for this column; none = the move is not allowed.
  const button = () => dragged && dragged.parentElement !== column &&
    dragged.querySelector(`form.moves button[value="${column.dataset.drop}"]`);
  column.addEventListener("dragover", (e) => {
    if (!button()) return;
    e.preventDefault();
    column.classList.add("over");
  });
  column.addEventListener("dragleave", (e) => {
    if (!column.contains(e.relatedTarget)) column.classList.remove("over");
  });
  column.addEventListener("drop", (e) => {
    const b = button();
    if (!b) return;
    e.preventDefault();
    b.form.requestSubmit(b);
  });
}
