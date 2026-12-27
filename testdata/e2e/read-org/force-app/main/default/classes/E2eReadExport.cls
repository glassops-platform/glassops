/** The one class the read-only user of the read end-to-end run may call. It only reads. */
@RestResource(urlMapping='/e2e/export')
global with sharing class E2eReadExport {
    @HttpGet
    global static List<String> notes() {
        List<String> names = new List<String>();
        for (E2E_Note__c note : [SELECT Name FROM E2E_Note__c WITH USER_MODE ORDER BY Name LIMIT 10]) {
            names.add(note.Name);
        }
        return names;
    }
}
