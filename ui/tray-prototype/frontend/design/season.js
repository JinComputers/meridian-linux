// Seasonal preference is supplied by the application settings.
(function () {
  'use strict';
  const seasons = ['winter', 'spring', 'summer', 'autumn'];

  function forDate(date) {
    const month = date.getMonth();
    return month < 2 || month === 11 ? 'winter'
      : month < 5 ? 'spring' : month < 8 ? 'summer' : 'autumn';
  }

  function resolve(preference, date) {
    return seasons.includes(preference) ? preference : forDate(date);
  }

  window.MeridianSeason = Object.freeze({forDate, resolve});
})();
