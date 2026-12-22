// Drag and drop on "Мої", and keeping the place on the page after a change.
// Everything also works without JavaScript, through the card page.
"use strict";

const toast = document.querySelector(".toast");
const board = document.querySelector(".board");
const rest = document.querySelector(".rest");
const placeKey = "place:" + location.pathname;

// The query only carries the notice: a reload or a bookmark must not show it again.
if (location.search) history.replaceState(null, "", location.pathname);

const saved = JSON.parse(sessionStorage.getItem(placeKey) || "null");
sessionStorage.removeItem(placeKey);
if (saved && toast) {
  if (rest) rest.open = saved.rest;
  const link = document.querySelector(`article[data-id="${Number(saved.card)}"] a`);
  (link || toast).focus({ preventScroll: true });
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
    sessionStorage.setItem(placeKey, JSON.stringify({
      card, y: scrollY, x: board ? board.scrollLeft : 0, rest: rest ? rest.open : false,
    }));
  });
}

let dragged = null;

for (const card of document.querySelectorAll(".board article")) {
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
    for (const z of document.querySelectorAll(".over")) z.classList.remove("over");
  });
}

for (const zone of document.querySelectorAll("[data-drop]")) {
  // The card's own form has a button for every allowed move.
  const button = () => dragged && !zone.contains(dragged) &&
    dragged.querySelector(`form.moves button[value="${zone.dataset.drop}"]`);
  zone.addEventListener("dragover", (e) => {
    if (!button()) return;
    e.preventDefault();
    zone.classList.add("over");
  });
  zone.addEventListener("dragleave", (e) => {
    if (!zone.contains(e.relatedTarget)) zone.classList.remove("over");
  });
  zone.addEventListener("drop", (e) => {
    const b = button();
    if (!b) return;
    e.preventDefault();
    b.form.requestSubmit(b);
  });
}
