/* Keep edits in place while the channel list refreshes. */
(() => {
  let selected = [];
  document.addEventListener('htmx:beforeSwap', event => {
    if (event.detail.target.id !== 'channel-choices') return;
    selected = [...document.querySelectorAll('#channel-choices input:checked')].map(input => input.value);
  });
  document.addEventListener('htmx:afterSwap', event => {
    if (event.detail.target.id !== 'channel-choices') return;
    for (const input of document.querySelectorAll('#channel-choices input')) input.checked = selected.includes(input.value);
  });
  document.addEventListener('change', event => {
    const form = event.target.closest('.rule-form');
    if (!form) return;
    if (event.target.name === 'channels') form.elements.channel_mode.value = 'pick';
    if (event.target.name === 'who') form.querySelector('[data-anyone-note]').hidden = event.target.value !== 'any';
  });
})();

// A folder link takes the person directly to its editable setting.
document.addEventListener('click', event => {
  if (!event.target.closest('a[href="#more-options"]')) return;
  const options = document.querySelector('#more-options');
  if (options) options.open = true;
});
