const fs = require("fs");

setInterval(() => {
  const stream = fs.createReadStream("large.log");
  stream.on("data", () => {});
}, 1000);
