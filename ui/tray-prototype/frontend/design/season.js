// Seasonal preference is supplied by the application settings.
(function () {
  'use strict';
  const seasons = ['winter', 'spring', 'summer', 'autumn'];

  // Unified calendar: Spring Mar 1 - May 31, Summer Jun 1 - Aug 31,
  // Autumn Sep 1 - Dec 1 (inclusive), Winter Dec 2 - Feb 28/29.
  function forDate(date) {
    const month = date.getMonth();
    const day = date.getDate();
    if ((month === 11 && day >= 2) || month < 2) return 'winter';
    if (month < 5) return 'spring';
    if (month < 8) return 'summer';
    return 'autumn';
  }

  function resolve(preference, date) {
    return seasons.includes(preference) ? preference : forDate(date);
  }

  window.MeridianSeason = Object.freeze({forDate, resolve});
})();
