// The source of a Go file of the program, found by its name: some tests compare what the pages show with the texts in the program.
const fs = require('fs'), path = require('path');
const INTERNAL = path.join(__dirname, '..', 'internal');
module.exports = (name) => {
  const all = fs.readdirSync(INTERNAL).map((d) => path.join(INTERNAL, d, name)).filter((f) => fs.existsSync(f));
  if (!all.length) throw new Error('no ' + name + ' in internal/');
  return all.map((f) => fs.readFileSync(f, 'utf8')).join('\n');
};
