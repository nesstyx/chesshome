// routes/blog.js — блог: HTML-страница комментариев.
//
// ВСЕ API-эндпоинты /api/blog* ПЕРЕНЕСЕНЫ В GO (go-service/internal/api/blog.go
// и blog_comments.go): список/чтение/создание/правка/удаление статей, лайки,
// комментарии, реакции, модерация. Роутинг — nginx-go-location.conf.
//
// Здесь остаётся только HTML-страница /blog/:id/comments — она отдаёт
// public/blog.html и проверяет существование статьи по кэшу Node (blogPosts),
// который синхронизируется с Go через internal-мост (server/internal-bridge.js).

const { path, blogPosts } = require('../core');

module.exports = function register(app) {

app.get('/blog/:id/comments', (req, res) => {
  const post = blogPosts.find(p => p.id === req.params.id);
  if (!post || post.status === 'hidden') return res.redirect('/404.html');
  res.sendFile(path.join(__dirname, '../../public/blog.html'));
});

};
