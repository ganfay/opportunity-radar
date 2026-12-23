// Drag and drop on "Мої", keys, and keeping the place on the page.
// Everything also works without JavaScript, through the card page.
"use strict";

const toast = document.querySelector(".toast");
const board = document.querySelector(".board");
const rest = document.querySelector(".rest");
const placeKey = "place:" + location.pathname;

// Notices travel in the query: a reload or a bookmark must not show them again.
const address = new URL(location.href);
for (const k of ["moved", "was", "changed", "error"]) address.searchParams.delete(k);
if (address.href !== location.href) history.replaceState(null, "", address);

// remember saves the place on this page; it is restored after a change here, or when the
// owner comes back from a card.
function remember(card) {
  sessionStorage.setItem(placeKey, JSON.stringify({
    card, y: scrollY, x: board ? board.scrollLeft : 0, rest: rest ? rest.open : false,
  }));
}
const saved = JSON.parse(sessionStorage.getItem(placeKey) || "null");
const cameBack = sessionStorage.getItem("back") !== null ||
  performance.getEntriesByType("navigation")[0]?.type === "back_forward";
sessionStorage.removeItem("back");
if (!location.pathname.startsWith("/cards/")) {
  sessionStorage.removeItem(placeKey);
  if (saved && (toast || cameBack)) {
    if (rest) rest.open = saved.rest;
    const link = document.querySelector(`article[data-id="${Number(saved.card)}"] h3 a`);
    (link || toast)?.focus({ preventScroll: true });
    if (board) board.scrollLeft = saved.x;
    scrollTo(0, saved.y);
  }
}
for (const link of document.querySelectorAll("article h3 a")) {
  link.addEventListener("click", () => remember(link.closest("article").dataset.id));
}
const back = document.querySelector(".bar .back");
back?.addEventListener("click", () => sessionStorage.setItem("back", "1"));

// Keys: Esc = back to the list, arrows = previous / next card, "/" = search.
addEventListener("keydown", (e) => {
  if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
  if (e.target.closest("input, textarea, [popover]")) return;
  const key = { Escape: ".bar .back", ArrowLeft: ".bar .prev", ArrowRight: ".bar .next", "/": ".find" }[e.key];
  const link = key && document.querySelector(key);
  if (!link) return;
  e.preventDefault();
  link.click();
});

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
    remember(form.action.match(/\/cards\/(\d+)\//)[1]);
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
