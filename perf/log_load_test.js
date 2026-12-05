import http from "k6/http";
import { uuidv4 } from "https://jslib.k6.io/k6-utils/1.4.0/index.js";
import { expect } from "https://jslib.k6.io/k6-testing/0.6.1/index.js";

export const options = {
  rps: 500,
};

export function setup() {
  return {
    apikey: __ENV.API_KEY,
  };
}

export default function (data) {
  const log = {
    eventid: uuidv4(),
    service: "luma",
    host: "h1",
    loglevel: "DEBUG",
    message: "login success",
    timestamp: Math.floor(Date.now() / 1000),
  };
  const response = http.post(
    "http://localhost:8080/v1/log",
    JSON.stringify(log),
    {
      headers: {
        Authorization: data.apikey,
        "Content-Type": "application/json",
      },
    },
  );

  expect(response.status).toBe(200);
}
