const middy = require('@middy/core');
const jsonBodyParser = require('@middy/http-json-body-parser');
const { onOrder } = require('../handlers');

const base = async (event) => {
  onOrder();
};

exports.handler = middy(base).use(jsonBodyParser());
