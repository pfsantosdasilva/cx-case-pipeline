(function () {
  'use strict';
  var form = document.getElementById('case-form');
  var result = document.getElementById('result');
  var button = document.getElementById('submit');

  function show(text, cls) {
    result.textContent = text;
    result.className = cls;
  }

  function wait(res) {
    var secs = parseInt(res.headers.get('Retry-After') || '', 10);
    return secs > 0 ? ' Try again in about ' + (secs < 60 ? secs + ' seconds' : Math.ceil(secs / 60) + ' minutes') + '.' : ' Try again later.';
  }

  form.addEventListener('submit', function (ev) {
    ev.preventDefault();
    var payload = {
      subject: form.elements.subject.value.trim(),
      body: form.elements.body.value.trim(),
      customer_email: form.elements.email.value.trim()
    };
    if (!payload.subject || !payload.body || !payload.customer_email) {
      show('Please fill in the subject, the message and an email address.', 'error');
      return;
    }
    button.disabled = true;
    show('Sending...', 'muted');
    fetch('/v1/cases', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        var err = data && data.error ? data.error : {};
        if (res.ok && data.id) {
          form.reset();
          show('Case received. Your case id is ' + data.id + '.', 'ok');
        } else if (res.status === 400) {
          var d = Array.isArray(err.details) && err.details.length ? ' ' + err.details.join('; ') : '';
          show('Please check the form.' + d, 'error');
        } else if (res.status === 429 && err.code === 'daily_limit') {
          show('The demo has reached its daily limit. Please come back tomorrow.', 'error');
        } else if (res.status === 429) {
          show('Too many submissions.' + wait(res), 'error');
        } else {
          show('Something went wrong (' + res.status + ').' + wait(res), 'error');
        }
      });
    }).catch(function () {
      show('Could not reach the service. Check your connection and try again.', 'error');
    }).then(function () {
      button.disabled = false;
    });
  });
})();
