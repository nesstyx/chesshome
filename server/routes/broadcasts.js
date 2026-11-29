// routes/broadcasts.js — трансляции (lichess broadcasts): HTML-страницы.
//
// ВСЕ API-эндпоинты ПЕРЕНЕСЕНЫ В GO (go-service/internal/api/broadcasts.go):
// список/создание/удаление трансляций и турниров, приём PGN от
// scripts/broadcast-pusher.js (x-broadcast-key), чат трансляции,
// привязка к турнирам. Роутинг — nginx-go-location.conf.
//
// Здесь остаются только HTML-страницы (sendVersionedHtml):
//   /broadcasts        — список ТУРНИРОВ (+ форма добавления для админов)
//   /broadcasts/t/:id  — страница турнира (список его партий)
//   /broadcasts/:id    — партия на весь экран

const { path, sendVersionedHtml } = require('../core');

module.exports = function register(app) {

app.get('/broadcasts', (req, res) =>
  sendVersionedHtml(res, path.join(__dirname, '../../public/broadcasts.html')));

// Страница турнира. Регистрируется ДО /broadcasts/:id, чтобы «t» не
// съелось как id партии.
app.get('/broadcasts/t/:id', (req, res) =>
  sendVersionedHtml(res, path.join(__dirname, '../../public/broadcast-tournament.html')));

app.get('/broadcasts/:id', (req, res) =>
  sendVersionedHtml(res, path.join(__dirname, '../../public/broadcast.html')));

};
